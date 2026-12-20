package montytest

import (
	"context"
	"crypto/rand"
	"fmt"
	"strings"
	"time"

	"github.com/regularkevvv/gomonty"
	"github.com/regularkevvv/gomonty/vfs"
)

// The host calls mirror crates/monty-datatest. Each fixture gets its own
// functions, objects, virtual files and environment.
type host struct {
	classes map[string]monty.Class
	owners  map[string]string
}

func pair(name string, v monty.Value) monty.Pair {
	return monty.Pair{Key: monty.String(name), Value: v}
}
func function(name string) monty.Value { return monty.FunctionValue(monty.Function{Name: name}) }
func numbers() monty.Value             { return monty.List(monty.Int(1), monty.Int(2), monty.Int(3)) }

func configureHost(opts *monty.RunOptions) {
	h := host{classes: make(map[string]monty.Class), owners: make(map[string]string)}
	for _, name := range []string{"Point", "MutablePoint", "User", "Empty"} {
		class, _ := monty.ClassValue(monty.Class{Name: name, IsDataclass: true}).Class()
		h.classes[name] = class
		h.owners[class.ID] = name
	}
	opts.Lookup = h.lookup
	opts.Functions = make(map[string]monty.ExternalFunction)
	var attrs monty.Dict
	for _, name := range strings.Fields("add_ints concat_strings return_value get_list raise_error async_call async_fail") {
		opts.Functions[name] = h.call
		attrs = append(attrs, pair(name, function(name)))
	}
	for _, name := range strings.Fields("make_point make_mutable_point make_empty make_user") {
		opts.Functions[name] = h.call
	}
	nested := monty.ModuleValue(monty.Module{Name: "tools.nested", Attrs: monty.Dict{
		pair("return_value", function("return_value")), pair("VERSION", monty.Int(7)),
	}})
	tools := monty.ModuleValue(monty.Module{Name: "tools", Attrs: append(attrs, pair("nested", nested))})

	files := vfs.NewMemoryFS()
	files.AddText("/virtual/file.txt", "hello world\n")
	files.AddText("/virtual/empty.txt", "")
	files.AddText("/virtual/subdir/nested.txt", "nested content")
	files.AddText("/virtual/subdir/deep/file.txt", "deep")
	files.AddText("/virtual/readonly.txt", "readonly")
	files.AddBytes("/virtual/data.bin", []byte{0, 1, 2, 3})
	fallback := vfs.Handler(files, vfs.MapEnvironment{"VIRTUAL_USER": "testuser", "VIRTUAL_HOME": "/virtual/home", "VIRTUAL_EMPTY": ""})
	opts.OS = func(ctx context.Context, c monty.OSCall) (monty.Result, error) {
		switch c.Function {
		case monty.OSImport:
			if c.Args[0].String() == "tools" {
				return monty.Return(tools), nil
			}
		case monty.OSUrandom:
			n := c.Args[0].Raw().(int64)
			if n < 0 || n > 1<<20 {
				return monty.Result{}, fmt.Errorf("invalid fixture random byte count %d", n)
			}
			data := make([]byte, n)
			_, err := rand.Read(data)
			return monty.Return(monty.Bytes(data)), err
		case monty.OSGetTypeHints:
			key := c.Args[1].String()
			if c.Args[0].String() == "class" {
				key = h.owners[key]
			}
			return monty.Return(typeHints(key)), nil
		}
		return fallback(ctx, c)
	}
}

func (h host) lookup(_ context.Context, q monty.NameLookup) (monty.Result, error) {
	if q.ObjectID == "" {
		switch q.VariableName {
		case "CONST_INT":
			return monty.Return(monty.Int(42)), nil
		case "CONST_STR":
			return monty.Return(monty.String("hello")), nil
		case "CONST_BOOL":
			return monty.Return(monty.Bool(true)), nil
		case "CONST_FLOAT":
			return monty.Return(monty.Float(3.14)), nil
		case "CONST_NONE":
			return monty.Return(monty.None()), nil
		case "CONST_LIST":
			return monty.Return(numbers()), nil
		}
	}
	name := h.owners[q.ObjectID]
	if (name == "Point" || name == "MutablePoint") && q.VariableName == "dimensions" {
		return monty.Return(monty.Int(2)), nil
	}
	if name == "MutablePoint" && q.VariableName == "boom" {
		return monty.Raise(monty.Exception{Type: "KeyError", Arg: &q.VariableName}), nil
	}
	return monty.NotHandled(), nil
}

type delayed struct{ result monty.Result }

func (w delayed) Wait(ctx context.Context) monty.Result {
	// The asyncio.wait fixture gives an unresolved external future 10ms.
	// Model a slower host so its timer can win.
	select {
	case <-time.After(50 * time.Millisecond):
	case <-ctx.Done():
	}
	return w.result
}

func (h host) call(_ context.Context, c monty.Call) (monty.Result, error) {
	a := c.Args
	var value monty.Value
	switch c.FunctionName {
	case "add_ints":
		value = monty.Int(a[0].Raw().(int64) + a[1].Raw().(int64))
	case "concat_strings":
		value = monty.String(a[0].String() + a[1].String())
	case "return_value":
		value = a[0]
	case "get_list":
		value = numbers()
	case "async_call":
		return monty.Pending(delayed{monty.Return(a[0])}), nil
	case "async_fail", "raise_error":
		message := a[1].String()
		ex := monty.Raise(monty.Exception{Type: a[0].String(), Arg: &message})
		if c.FunctionName == "async_fail" {
			return monty.Pending(delayed{ex}), nil
		}
		return ex, nil
	case "make_point":
		value = h.point("Point", 1, 2)
	case "make_mutable_point":
		value = h.point("MutablePoint", 1, 2)
	case "make_user":
		value = h.newObject("User", monty.Dict{pair("name", a[0]), pair("active", monty.Bool(true))}, "greeting")
	case "make_empty":
		value = h.newObject("Empty", nil)
	default:
		return monty.Result{}, fmt.Errorf("unknown fixture function %s", c.FunctionName)
	}
	return monty.Return(value), nil
}

func (h host) point(name string, x, y int64) monty.Value {
	methods := []string{"sum", "add", "scale", "describe"}
	if name == "MutablePoint" {
		methods = []string{"sum", "shift"}
	}
	return h.newObject(name, monty.Dict{pair("x", monty.Int(x)), pair("y", monty.Int(y))}, methods...)
}

func (h host) newObject(name string, attrs monty.Dict, methods ...string) monty.Value {
	obj := monty.Instance{Class: h.classes[name], Attrs: attrs, Methods: map[string]monty.MethodHandler{"__call__": h.method}}
	for _, key := range methods {
		obj.Methods[key] = h.method
	}
	value := monty.InstanceValue(obj)
	created, _ := value.Instance()
	h.owners[created.ID] = name
	return value
}

func (h host) method(_ context.Context, c monty.Call) (monty.Result, error) {
	self, _ := c.Args[0].Instance()
	a := c.Args[1:]
	switch c.FunctionName {
	case "__call__":
		msg := fmt.Sprintf("'%s' object is not callable", self.Class.Name)
		return monty.Raise(monty.Exception{Type: "TypeError", Arg: &msg}), nil
	case "greeting":
		return monty.Return(monty.String("Hello, " + self.Attrs[0].Value.String() + "!")), nil
	}
	x, y := self.Attrs[0].Value.Raw().(int64), self.Attrs[1].Value.Raw().(int64)
	switch c.FunctionName {
	case "sum":
		return monty.Return(monty.Int(x + y)), nil
	case "shift":
		return monty.Return(monty.None()), nil
	case "add":
		return monty.Return(h.point("Point", x+a[0].Raw().(int64), y+a[1].Raw().(int64))), nil
	case "scale":
		n := a[0].Raw().(int64)
		return monty.Return(h.point("Point", x*n, y*n)), nil
	case "describe":
		label := "point"
		if len(a) > 0 {
			label = a[0].String()
		} else if len(c.Kwargs) > 0 {
			label = c.Kwargs[0].Value.String()
		}
		return monty.Return(monty.String(fmt.Sprintf("%s(%d, %d)", label, x, y))), nil
	default:
		return monty.Result{}, fmt.Errorf("unknown fixture method %s", c.FunctionName)
	}
}

// The test host supplies real Python type objects for builtin annotations
// and text for annotations the worker should leave as forward references.
func typeHints(name string) monty.Value {
	declarations := map[string]string{
		"add_ints": "a:int b:int return:int", "concat_strings": "a:str b:str return:str",
		"return_value": "x:object return:object", "get_list": "return:list[int]",
		"raise_error": "exc_type:str message:str return:NoneType",
		"make_point":  "return:test_fixtures.Point", "make_mutable_point": "return:test_fixtures.MutablePoint",
		"make_user": "name:str return:test_fixtures.User", "make_empty": "return:test_fixtures.Empty",
		"async_call": "x:object return:asyncio.Future[object]", "async_fail": "exc_type:str message:str return:asyncio.Future[None]",
		"Point": "x:int y:int", "MutablePoint": "x:int y:int", "User": "name:str active:bool",
	}
	var attrs monty.Dict
	for _, decl := range strings.Fields(declarations[name]) {
		key, typ, _ := strings.Cut(decl, ":")
		v := monty.TypeValue(monty.Type{Name: typ})
		if strings.ContainsAny(typ, ".[") {
			v = monty.String(typ)
		}
		attrs = append(attrs, pair(key, v))
	}
	return monty.DictValue(attrs)
}
