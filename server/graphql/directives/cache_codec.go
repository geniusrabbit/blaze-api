package directives

import (
	"encoding/json"
	"errors"
	"reflect"
	"strconv"
	"sync"
)

// cacheEnvelope is the form a value takes in the shared (L2) cache. The value
// is JSON-encoded into Data and decoded into a new value of the type named by
// Type. A value that implements CacheEncodable and CacheDecodable is kept in
// Raw in its own format instead.
type cacheEnvelope struct {
	Type string          `json:"t,omitempty"`
	Data json.RawMessage `json:"d,omitempty"`
	Raw  []byte          `json:"r,omitempty"`
}

// CacheEncodable lets a value choose its own format in the shared cache.
// It must also implement CacheDecodable.
type CacheEncodable interface {
	EncodableCacheValue() ([]byte, error)
}

// CacheDecodable restores a value written by CacheEncodable.
type CacheDecodable interface {
	DecodableCacheValue([]byte) error
}

var (
	errNotDecodable = errors.New("cache: value implements CacheEncodable but not CacheDecodable")
	errUnknownType  = errors.New("cache: the type of the cached value is not registered")
)

// cacheTypes maps type names to the Go types that the shared cache can decode.
// A type is added when a value of it is cached, or with RegisterCacheType.
var cacheTypes sync.Map // map[string]reflect.Type

// RegisterCacheType makes values of type T decodable from the shared cache
// before this process has cached one itself, so that a new replica reads
// entries that other replicas wrote. T is the type the resolver returns,
// for example []*models.Campaign or *models.Campaign.
func RegisterCacheType[T any]() {
	registerCacheType(reflect.TypeFor[T]())
}

func registerCacheType(typ reflect.Type) string {
	name := cacheTypeName(typ)
	cacheTypes.LoadOrStore(name, typ)
	return name
}

// cacheTypeName is like reflect.Type.String but names packages by their full
// import path, so types of the same name in two packages don't collide.
func cacheTypeName(typ reflect.Type) string {
	if typ.Name() != "" {
		if typ.PkgPath() == "" {
			return typ.String() // a predeclared type, or a generic instance
		}
		return typ.PkgPath() + "." + typ.Name()
	}
	switch typ.Kind() {
	case reflect.Pointer:
		return "*" + cacheTypeName(typ.Elem())
	case reflect.Slice:
		return "[]" + cacheTypeName(typ.Elem())
	case reflect.Array:
		return "[" + strconv.Itoa(typ.Len()) + "]" + cacheTypeName(typ.Elem())
	case reflect.Map:
		return "map[" + cacheTypeName(typ.Key()) + "]" + cacheTypeName(typ.Elem())
	}
	return typ.String()
}

// encodeCacheValue builds the envelope of a resolver result. A nil result has
// no type and decodes back to nil.
func encodeCacheValue(value any) (*cacheEnvelope, error) {
	if value == nil {
		return &cacheEnvelope{}, nil
	}
	env := &cacheEnvelope{Type: registerCacheType(reflect.TypeOf(value))}
	if encodable, ok := value.(CacheEncodable); ok {
		if _, ok := value.(CacheDecodable); !ok {
			return nil, errNotDecodable
		}
		data, err := encodable.EncodableCacheValue()
		if err != nil {
			return nil, err
		}
		env.Raw = data
		return env, nil
	}
	data, err := json.Marshal(value)
	if err != nil {
		return nil, err
	}
	env.Data = data
	return env, nil
}

// decodeCacheValue restores a value of the type the resolver returned.
func decodeCacheValue(env *cacheEnvelope) (any, error) {
	if env.Type == "" {
		return nil, nil
	}
	typ, ok := cacheTypes.Load(env.Type)
	if !ok {
		return nil, errUnknownType
	}
	rtyp := typ.(reflect.Type)

	// A pointer type decodes into a new value of its element type
	isPtr := rtyp.Kind() == reflect.Pointer
	target := reflect.New(rtyp)
	if isPtr {
		target = reflect.New(rtyp.Elem())
	}
	if decodable, ok := target.Interface().(CacheDecodable); ok && env.Raw != nil {
		if err := decodable.DecodableCacheValue(env.Raw); err != nil {
			return nil, err
		}
	} else if err := json.Unmarshal(env.Data, target.Interface()); err != nil {
		return nil, err
	}
	if isPtr {
		return target.Interface(), nil
	}
	return target.Elem().Interface(), nil
}
