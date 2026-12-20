package monty

import (
	"crypto/rand"
	"fmt"
	"slices"
)

// Time is a Python datetime.time, including the optional UTC offset and fold.
type Time struct {
	Hour          uint8   `json:"hour"`
	Minute        uint8   `json:"minute"`
	Second        uint8   `json:"second"`
	Microsecond   uint32  `json:"microsecond"`
	OffsetSeconds *int32  `json:"offset_seconds,omitempty"`
	TimezoneName  *string `json:"timezone_name,omitempty"`
	Fold          uint8   `json:"fold"`
}

// Decimal preserves the exact spelling of a Python decimal.Decimal, including
// scale, negative zero and special values. Monty validates it on import.
type Decimal string

// Class describes a Python class. IDs are UUIDs scoped to the application.
// Equality and hash describe how the sandbox compares instances of its own
// classes. Host object identity is determined by UUID.
// The possible rules are "identity", "fields", "custom" and, for Hash only,
// "unhashable". The zero value of either rule means identity.
type Class struct {
	Name           string                   `json:"name"`
	ID             string                   `json:"id"`
	HostDefined    bool                     `json:"host_defined"`
	IsDataclass    bool                     `json:"is_dataclass,omitempty"`
	Attrs          Dict                     `json:"attrs,omitempty"`
	Equality       string                   `json:"eq,omitempty"`
	EqualityFields []string                 `json:"eq_fields,omitempty"`
	Hash           string                   `json:"hash,omitempty"`
	HashFields     []string                 `json:"hash_fields,omitempty"`
	Methods        map[string]MethodHandler `json:"-"`
}

// Instance carries its class and its own UUID. Methods stay in the Go host.
type Instance struct {
	Class   Class                    `json:"class"`
	ID      string                   `json:"id"`
	Attrs   Dict                     `json:"attrs,omitempty"`
	Methods map[string]MethodHandler `json:"-"`
}

// Module is a host module returned by an OSImport handler.
type Module struct {
	Name  string `json:"name"`
	ID    string `json:"id"`
	Attrs Dict   `json:"attrs,omitempty"`
}

// SourceRange locates a suspension in the Python source using a half-open
// range of UTF-8 byte offsets.
type SourceRange struct {
	Filename string `msgpack:"filename" json:"filename"`
	Start    uint32 `msgpack:"start" json:"start"`
	End      uint32 `msgpack:"end" json:"end"`
}

func objectID() string {
	var id [16]byte
	rand.Read(id[:])
	id[6] = id[6]&0x0f | 0x40
	id[8] = id[8]&0x3f | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", id[:4], id[4:6], id[6:8], id[8:10], id[10:])
}

// NotImplemented returns Python's NotImplemented singleton.
func NotImplemented() Value { return Value{kind: valueKindNotImplemented} }

// Complex returns a Python complex value.
func Complex(value complex128) Value { return Value{kind: valueKindComplex, data: value} }

// Complex returns the complex number if present.
func (v Value) Complex() (complex128, bool) { x, ok := v.data.(complex128); return x, ok }

// TimeValue returns a datetime.time value.
func TimeValue(value Time) Value { return Value{kind: valueKindTime, data: value} }

// Time returns the datetime.time payload if present.
func (v Value) Time() (Time, bool) { x, ok := v.data.(Time); return x, ok }

// DecimalValue returns an exact decimal value.
func DecimalValue(value Decimal) Value { return Value{kind: valueKindDecimal, data: value} }

// Decimal returns the decimal payload if present.
func (v Value) Decimal() (Decimal, bool) { x, ok := v.data.(Decimal); return x, ok }

func copyClass(c Class) Class {
	if c.ID == "" {
		c.ID = objectID()
		c.HostDefined = true
	}
	c.Attrs = slices.Clone(c.Attrs)
	c.EqualityFields = slices.Clone(c.EqualityFields)
	c.HashFields = slices.Clone(c.HashFields)
	return c
}

// ClassValue returns a class. Without an ID this creates a fresh host class.
// Reuse the returned Class for multiple instances of the same class.
func ClassValue(c Class) Value { return aggregate(valueKindClass, copyClass(c)) }

// Class returns a class payload if present.
func (v Value) Class() (Class, bool) { x, ok := v.data.(Class); return x, ok }

// InstanceValue returns an instance, assigning a UUID if omitted.
func InstanceValue(instance Instance) Value {
	instance.Class = copyClass(instance.Class)
	if instance.ID == "" {
		instance.ID = objectID()
	}
	instance.Attrs = slices.Clone(instance.Attrs)
	return aggregate(valueKindInstance, instance)
}

// Instance returns a class instance if present.
func (v Value) Instance() (Instance, bool) { x, ok := v.data.(Instance); return x, ok }

// ModuleValue returns a module, assigning a UUID if omitted.
func ModuleValue(module Module) Value {
	if module.ID == "" {
		module.ID = objectID()
	}
	module.Attrs = slices.Clone(module.Attrs)
	return aggregate(valueKindModule, module)
}

// Module returns the host module payload if present.
func (v Value) Module() (Module, bool) { x, ok := v.data.(Module); return x, ok }
