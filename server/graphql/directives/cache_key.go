package directives

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"reflect"
	"slices"
	"strings"

	"github.com/99designs/gqlgen/graphql"
	"github.com/demdxx/gocast/v2"

	"github.com/geniusrabbit/blaze-api/pkg/context/session"
)

// cacheKeyPrefix versions the cache entries; entries of older formats are ignored.
const cacheKeyPrefix = "gqlcache:v3:"

// maxPlainKeyValue is the longest value put in a key as it is; longer ones are hashed.
const maxPlainKeyValue = 64

// sessionCacheKeyPrefix scopes cache entries to the session user, account
// and credential scopes, because resolvers filter data by them.
func sessionCacheKeyPrefix(ctx context.Context) string {
	var userID, accountID uint64
	userObj, accountObj := session.UserAccount(ctx)
	if !gocast.IsNil(userObj) {
		userID = userObj.GetID()
	}
	if !gocast.IsNil(accountObj) {
		accountID = accountObj.GetID()
	}
	prefix := fmt.Sprintf("%su%d:a%d:", cacheKeyPrefix, userID, accountID)
	if scopes, ok := session.CredentialScopes(ctx); ok {
		slices.Sort(scopes)
		prefix += "s" + strings.Join(scopes, ",") + ":"
	}
	return prefix
}

// fieldCacheKey builds the key of a field value, after the session prefix.
//
// Without key and fields it holds all the field arguments and, for a field of
// an object (not a root field), the object's ID, so different arguments or
// parents never share an entry. With fields only the listed values make the
// key: argument names, query variables, or ".Name" for a field of the parent
// object. key is a template with {field} placeholders.
func fieldCacheKey(fc *graphql.FieldContext, opCtx *graphql.OperationContext, obj any, keyTmp string, fields []string) string {
	var path string
	if fc != nil {
		path = fc.Object + "." + fc.Field.Name
	} else {
		path = fmt.Sprintf("%T", obj)
	}

	if keyTmp == "" && len(fields) == 0 {
		var key strings.Builder
		key.WriteString(path)
		if fc != nil && len(fc.Args) > 0 {
			key.WriteString("(" + cacheKeyValue(fc.Args) + ")")
		}
		if !gocast.IsNil(obj) {
			key.WriteString("@" + objectKeyValue(obj))
		}
		return key.String()
	}

	if keyTmp == "" {
		keyTmp = path + "@{" + strings.Join(fields, "}:{") + "}"
	}
	for _, field := range fields {
		keyTmp = strings.ReplaceAll(keyTmp, "{"+field+"}", cacheKeyValue(fieldValue(fc, opCtx, obj, field)))
	}
	return keyTmp
}

// fieldValue looks a key field up: ".Name" or "this.Name" in the parent
// object, otherwise in the field arguments and then the query variables.
func fieldValue(fc *graphql.FieldContext, opCtx *graphql.OperationContext, obj any, field string) any {
	if name, ok := strings.CutPrefix(field, "."); ok {
		return objectFieldValue(obj, name)
	}
	if name, ok := strings.CutPrefix(field, "this."); ok {
		return objectFieldValue(obj, name)
	}
	if fc != nil {
		if v, ok := fc.Args[field]; ok {
			return v
		}
	}
	if opCtx != nil {
		return opCtx.Variables[field]
	}
	return nil
}

func objectFieldValue(obj any, name string) any {
	if gocast.IsNil(obj) {
		return nil
	}
	if v, _ := gocast.StructFieldValue(obj, name); v != nil {
		return v
	}
	objMap := gocast.Map[string, any](obj, `json`)
	if v := objMap[name]; v != nil {
		return v
	}
	return objMap[strings.ToLower(name)]
}

// objectKeyValue identifies the parent object: by its ID when it has one,
// otherwise by its content.
func objectKeyValue(obj any) string {
	type idGetter interface{ GetID() uint64 }
	if o, ok := obj.(idGetter); ok {
		return gocast.Str(o.GetID())
	}
	if id, _ := gocast.StructFieldValue(obj, "ID"); !gocast.IsNil(id) {
		return cacheKeyValue(id)
	}
	return cacheKeyValue(obj)
}

// cacheKeyValue renders a value for a key. Scalars are written as they are;
// other values as canonical JSON (map keys sorted), hashed when long.
// Pointers are followed, so equal values give equal keys.
func cacheKeyValue(obj any) string {
	if gocast.IsNil(obj) {
		return "null"
	}
	type valueHash interface{ KeyHash() string }
	if v, ok := obj.(valueHash); ok {
		return v.KeyHash()
	}

	val := reflect.ValueOf(obj)
	for val.Kind() == reflect.Pointer {
		val = val.Elem()
	}
	var s string
	switch val.Kind() {
	case reflect.String:
		s = val.String()
	case reflect.Bool, reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64,
		reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64,
		reflect.Float32, reflect.Float64:
		s = fmt.Sprint(val.Interface())
	default:
		data, err := json.Marshal(val.Interface())
		if err != nil {
			s = fmt.Sprintf("%#v", val.Interface())
		} else {
			s = string(data)
		}
	}
	if len(s) > maxPlainKeyValue {
		sum := sha256.Sum256([]byte(s))
		return "h" + hex.EncodeToString(sum[:16])
	}
	return s
}
