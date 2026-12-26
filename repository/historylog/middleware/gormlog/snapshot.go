package gormlog

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"reflect"
	"strings"

	"github.com/demdxx/gocast/v2"
	"gorm.io/gorm/schema"

	historylogModels "github.com/geniusrabbit/blaze-api/repository/historylog/models"
)

// sensitiveFieldParts mark columns whose values are never stored in the history.
var sensitiveFieldParts = []string{"password", "secret", "token", "salt", "hash", "api_key", "apikey", "private_key"}

// Values of the struct tag `historylog`.
const (
	tagExclude = "-"      // the column never appears in the history
	tagRedact  = "redact" // a change is recorded without the values
	tagAllow   = "allow"  // stored even if the name looks sensitive
)

// IsSensitiveField reports whether the values of the column must not be stored
// in the history. The struct tag `historylog:"-|redact|allow"` wins over the name.
func IsSensitiveField(field *schema.Field) bool {
	switch field.Tag.Get("historylog") {
	case tagExclude, tagRedact:
		return true
	case tagAllow:
		return false
	}
	return isSensitiveName(field.DBName)
}

func isSensitiveName(name string) bool {
	name = strings.ToLower(name)
	for _, part := range sensitiveFieldParts {
		if strings.Contains(name, part) {
			return true
		}
	}
	return false
}

func (c *config) isSensitive(field *schema.Field) bool {
	if _, ok := c.redact[strings.ToLower(field.DBName)]; ok {
		return true
	}
	return IsSensitiveField(field)
}

// row is the encoded state of one object.
type row struct {
	key    string // values of the primary key joined with ":"
	id     uint64 // numeric primary key, 0 for other kinds of keys
	keys   []any
	values map[string]json.RawMessage // every column but the excluded ones
}

// snapshot encodes the value right away: the model may be changed later.
func snapshot(ctx context.Context, sch *schema.Schema, rv reflect.Value) row {
	r := row{values: make(map[string]json.RawMessage, len(sch.DBNames))}
	r.keys, r.key, r.id = primaryKey(ctx, sch, rv)
	for _, name := range sch.DBNames {
		field := sch.FieldsByDBName[name]
		if field.Tag.Get("historylog") == tagExclude {
			continue
		}
		r.values[name] = encode(fieldValue(ctx, field, rv))
	}
	return r
}

func fieldValue(ctx context.Context, field *schema.Field, rv reflect.Value) any {
	value, isZero := field.ValueOf(ctx, rv)
	if field.Serializer == nil {
		return value
	}
	// ValueOf wraps such fields in an internal type of gorm
	if isZero {
		return nil
	}
	return field.ReflectValueOf(ctx, rv).Interface()
}

func encode(value any) json.RawMessage {
	data, err := json.Marshal(value)
	if err != nil {
		data, _ = json.Marshal(fmt.Sprintf("<%T: not encodable>", value))
	}
	return data
}

// primaryKey returns no key if none of its parts is set.
func primaryKey(ctx context.Context, sch *schema.Schema, rv reflect.Value) (keys []any, key string, id uint64) {
	var (
		parts = make([]string, 0, len(sch.PrimaryFields))
		isSet bool
	)
	for _, field := range sch.PrimaryFields {
		value, isZero := field.ValueOf(ctx, rv)
		isSet = isSet || !isZero
		keys = append(keys, value)
		parts = append(parts, keyString(value))
	}
	if !isSet {
		return nil, "", 0
	}
	if len(keys) == 1 {
		id = gocast.Uint64(keys[0])
	}
	return keys, strings.Join(parts, ":"), id
}

func keyString(value any) string {
	if s, ok := value.(fmt.Stringer); ok {
		return s.String()
	}
	return gocast.Str(value)
}

// data returns the columns without the sensitive ones.
func (c *config) data(sch *schema.Schema, r row) map[string]any {
	data := make(map[string]any, len(r.values))
	for name, value := range r.values {
		if !c.isSensitive(sch.FieldsByDBName[name]) {
			data[name] = value
		}
	}
	return data
}

// diff returns the columns with different values.
func (c *config) diff(sch *schema.Schema, before, after row) map[string]historylogModels.FieldChange {
	changes := map[string]historylogModels.FieldChange{}
	for name, value := range after.values {
		old := before.values[name]
		if bytes.Equal(old, value) {
			continue
		}
		if c.isSensitive(sch.FieldsByDBName[name]) {
			changes[name] = historylogModels.FieldChange{Redacted: true}
		} else {
			changes[name] = historylogModels.FieldChange{Old: old, New: value}
		}
	}
	return changes
}
