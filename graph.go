package monty

import (
	"fmt"
	"math"
	"math/big"
)

// Child references are indices into a post-order array. Values and call
// arguments use the same graph format so an alias never expands into a tree.
type wireValue struct {
	Nodes []wireNode `msgpack:"nodes"`
	Root  uint32     `msgpack:"root"`
}

type wireCallArgs struct {
	Nodes  []wireNode  `msgpack:"nodes"`
	Args   []uint32    `msgpack:"args"`
	Kwargs [][2]uint32 `msgpack:"kwargs"`
}

type wireNode struct {
	Kind           uint8       `msgpack:"kind"`
	Bool           bool        `msgpack:"bool,omitempty"`
	Int            int64       `msgpack:"int,omitempty"`
	BigInt         string      `msgpack:"big_int,omitempty"`
	Float          *float64    `msgpack:"float,omitempty"`
	Imag           *float64    `msgpack:"imag,omitempty"`
	String         string      `msgpack:"string,omitempty"`
	Bytes          []byte      `msgpack:"bytes,omitempty"`
	Items          []uint32    `msgpack:"items,omitempty"`
	Pairs          [][2]uint32 `msgpack:"pairs,omitempty"`
	TypeName       string      `msgpack:"type_name,omitempty"`
	FieldNames     []string    `msgpack:"field_names,omitempty"`
	ExcType        string      `msgpack:"exc_type,omitempty"`
	Arg            *string     `msgpack:"arg,omitempty"`
	Name           string      `msgpack:"name,omitempty"`
	ID             string      `msgpack:"id,omitempty"`
	Class          *uint32     `msgpack:"class,omitempty"`
	HostDefined    bool        `msgpack:"host_defined,omitempty"`
	IsDataclass    bool        `msgpack:"is_dataclass,omitempty"`
	Equality       string      `msgpack:"eq,omitempty"`
	EqualityFields []string    `msgpack:"eq_fields,omitempty"`
	Hash           string      `msgpack:"hash,omitempty"`
	HashFields     []string    `msgpack:"hash_fields,omitempty"`
	Docstring      *string     `msgpack:"docstring,omitempty"`
	Async          bool        `msgpack:"is_async,omitempty"`
	FileMode       string      `msgpack:"file_mode,omitempty"`
	Position       uint64      `msgpack:"position,omitempty"`
	Year           int32       `msgpack:"year,omitempty"`
	Month          uint8       `msgpack:"month,omitempty"`
	Day            uint8       `msgpack:"day,omitempty"`
	Hour           uint8       `msgpack:"hour,omitempty"`
	Minute         uint8       `msgpack:"minute,omitempty"`
	Second         uint8       `msgpack:"second,omitempty"`
	Microsecond    uint32      `msgpack:"microsecond,omitempty"`
	OffsetSecs     *int32      `msgpack:"offset_seconds,omitempty"`
	TimezoneName   *string     `msgpack:"timezone_name,omitempty"`
	Fold           uint8       `msgpack:"fold,omitempty"`
	Days           int32       `msgpack:"days,omitempty"`
	Seconds        int32       `msgpack:"seconds,omitempty"`
	Microseconds   int32       `msgpack:"microseconds,omitempty"`
}

// Handlers never cross the native boundary. A high-level run or REPL owns
// this table and collects its entries while encoding inputs and call results.
type receiverRegistry map[string]Value

type graphEncoder struct {
	receivers receiverRegistry
	nodes     []wireNode
	seen      map[*byte]uint32
	classes   map[string]uint32
}

func (receivers receiverRegistry) encode(value Value) (wireValue, error) {
	g := graphEncoder{receivers: receivers, seen: make(map[*byte]uint32)}
	root, err := g.add(value)
	if err != nil {
		return wireValue{}, err
	}
	return wireValue{Nodes: g.nodes, Root: root}, nil
}

func (g *graphEncoder) add(v Value) (uint32, error) {
	// Instances carry a copy of Class, so shared Go Value tokens alone
	// cannot preserve the class node shared by many instances.
	if c, ok := v.Class(); ok && c.ID != "" {
		if id, found := g.classes[c.ID]; found {
			return id, nil
		}
	}
	if v.identity != nil {
		if id, ok := g.seen[v.identity]; ok {
			if id == math.MaxUint32 {
				return 0, fmt.Errorf("cyclic Go value cannot be used as a Monty input")
			}
			return id, nil
		}
		g.seen[v.identity] = math.MaxUint32
	}
	node, err := g.encode(v)
	if err != nil {
		return 0, err
	}
	if uint64(len(g.nodes)) >= math.MaxUint32 {
		return 0, fmt.Errorf("Monty input has too many nodes")
	}
	id := uint32(len(g.nodes))
	g.nodes = append(g.nodes, node)
	if node.Kind == wireValueClass && node.ID != "" {
		if g.classes == nil {
			g.classes = make(map[string]uint32)
		}
		g.classes[node.ID] = id
	}
	if v.identity != nil {
		g.seen[v.identity] = id
	}
	return id, nil
}

func (g *graphEncoder) items(kind uint8, values []Value) (wireNode, error) {
	node := wireNode{Kind: kind, Items: make([]uint32, len(values))}
	for i, v := range values {
		id, err := g.add(v)
		if err != nil {
			return wireNode{}, err
		}
		node.Items[i] = id
	}
	return node, nil
}

func (g *graphEncoder) pairs(node wireNode, pairs Dict) (wireNode, error) {
	node.Pairs = make([][2]uint32, len(pairs))
	for i, pair := range pairs {
		k, err := g.add(pair.Key)
		if err != nil {
			return wireNode{}, err
		}
		v, err := g.add(pair.Value)
		if err != nil {
			return wireNode{}, err
		}
		node.Pairs[i] = [2]uint32{k, v}
	}
	return node, nil
}

func (g *graphEncoder) encode(v Value) (wireNode, error) {
	switch v.Kind() {
	case valueKindNone:
		return wireNode{Kind: wireValueNone}, nil
	case valueKindEllipsis:
		return wireNode{Kind: wireValueEllipsis}, nil
	case valueKindNotImplemented:
		return wireNode{Kind: wireValueNotImplemented}, nil
	case valueKindBool:
		return wireNode{Kind: wireValueBool, Bool: v.data.(bool)}, nil
	case valueKindInt:
		return wireNode{Kind: wireValueInt, Int: v.data.(int64)}, nil
	case valueKindBigInt:
		return wireNode{Kind: wireValueBigInt, BigInt: v.data.(*big.Int).String()}, nil
	case valueKindFloat:
		f := v.data.(float64)
		return wireNode{Kind: wireValueFloat, Float: &f}, nil
	case valueKindComplex:
		c := v.data.(complex128)
		r, i := real(c), imag(c)
		return wireNode{Kind: wireValueComplex, Float: &r, Imag: &i}, nil
	case valueKindString:
		return wireNode{Kind: wireValueString, String: v.data.(string)}, nil
	case valueKindDecimal:
		return wireNode{Kind: wireValueDecimal, String: string(v.data.(Decimal))}, nil
	case valueKindBytes:
		return wireNode{Kind: wireValueBytes, Bytes: v.data.([]byte)}, nil
	case valueKindList:
		return g.items(wireValueList, v.data.([]Value))
	case valueKindTuple:
		return g.items(wireValueTuple, v.data.(Tuple))
	case valueKindNamedTuple:
		t := v.data.(NamedTuple)
		node, err := g.items(wireValueNamedTuple, t.Values)
		node.TypeName = t.TypeName
		node.FieldNames = t.FieldNames
		return node, err
	case valueKindDict:
		return g.pairs(wireNode{Kind: wireValueDict}, v.data.(Dict))
	case valueKindSet:
		return g.items(wireValueSet, v.data.(Set))
	case valueKindFrozenSet:
		return g.items(wireValueFrozenSet, v.data.(FrozenSet))
	case valueKindException:
		e := v.data.(Exception)
		return wireNode{Kind: wireValueException, ExcType: e.Type, Arg: e.Arg}, nil
	case valueKindPath:
		return wireNode{Kind: wireValuePath, String: string(v.data.(Path))}, nil
	case valueKindDataclass:
		d := v.data.(Dataclass)
		if g.receivers != nil && len(d.Methods) > 0 {
			g.receivers[d.ID] = v
		}
		// Reserve a UUID namespace for the legacy numeric class ID. Each
		// instance gets a separate UUID so methods never share a receiver.
		class := Class{Name: d.Name, ID: fmt.Sprintf("00000000-0000-8000-%04x-%012x", d.TypeID>>48, d.TypeID&0xffffffffffff), HostDefined: true, IsDataclass: true}
		return g.encode(InstanceValue(Instance{Class: class, ID: d.ID, Attrs: d.Attrs}))
	case valueKindClass:
		c := v.data.(Class)
		if g.receivers != nil && len(c.Methods) > 0 {
			g.receivers[c.ID] = v
		}
		return g.pairs(wireNode{Kind: wireValueClass, Name: c.Name, ID: c.ID, HostDefined: c.HostDefined, IsDataclass: c.IsDataclass, Equality: c.Equality, EqualityFields: c.EqualityFields, Hash: c.Hash, HashFields: c.HashFields}, c.Attrs)
	case valueKindInstance:
		obj := v.data.(Instance)
		if g.receivers != nil && len(obj.Methods) > 0 {
			g.receivers[obj.ID] = v
		}
		class, err := g.add(Value{kind: valueKindClass, data: obj.Class})
		if err != nil {
			return wireNode{}, err
		}
		return g.pairs(wireNode{Kind: wireValueInstance, ID: obj.ID, Class: &class}, obj.Attrs)
	case valueKindModule:
		m := v.data.(Module)
		return g.pairs(wireNode{Kind: wireValueModule, Name: m.Name, ID: m.ID}, m.Attrs)
	case valueKindFunction:
		f := v.data.(Function)
		return wireNode{Kind: wireValueFunction, Name: f.Name, Docstring: f.Docstring, Async: f.Async}, nil
	case valueKindRepr:
		return wireNode{Kind: wireValueRepr, String: v.data.(string)}, nil
	case valueKindCycle:
		return wireNode{Kind: wireValueCycle, String: v.data.(Cycle).Placeholder}, nil
	case valueKindDate:
		d := v.data.(Date)
		return wireNode{Kind: wireValueDate, Year: d.Year, Month: d.Month, Day: d.Day}, nil
	case valueKindDateTime:
		d := v.data.(DateTime)
		return wireNode{Kind: wireValueDateTime, Year: d.Year, Month: d.Month, Day: d.Day, Hour: d.Hour, Minute: d.Minute, Second: d.Second, Microsecond: d.Microsecond, OffsetSecs: d.OffsetSeconds, TimezoneName: d.TimezoneName}, nil
	case valueKindTime:
		t := v.data.(Time)
		return wireNode{Kind: wireValueTime, Hour: t.Hour, Minute: t.Minute, Second: t.Second, Microsecond: t.Microsecond, OffsetSecs: t.OffsetSeconds, TimezoneName: t.TimezoneName, Fold: t.Fold}, nil
	case valueKindTimeDelta:
		d := v.data.(TimeDelta)
		return wireNode{Kind: wireValueTimeDelta, Days: d.Days, Seconds: d.Seconds, Microseconds: d.Microseconds}, nil
	case valueKindTimeZone:
		z := v.data.(TimeZone)
		return wireNode{Kind: wireValueTimeZone, Days: z.OffsetSeconds, TimezoneName: z.Name}, nil
	case valueKindType:
		t := v.data.(Type)
		if t.Instance {
			return wireNode{}, fmt.Errorf("use ClassValue for a user-defined type")
		}
		return wireNode{Kind: wireValueType, TypeName: t.Name}, nil
	case valueKindBuiltin:
		return wireNode{Kind: wireValueBuiltinFunction, Name: v.data.(BuiltinFunction).Name}, nil
	case valueKindFileHandle:
		f := v.data.(FileHandle)
		return wireNode{Kind: wireValueFileHandle, String: string(f.Path), FileMode: f.Mode, Position: f.Position}, nil
	default:
		return wireNode{}, fmt.Errorf("unsupported value kind %q", v.Kind())
	}
}

type decodedGraph []Value

func decodeGraph(nodes []wireNode) (decodedGraph, error) {
	g := make(decodedGraph, 0, len(nodes))
	for i := range nodes {
		// A node can only refer to already validated entries.
		value, err := g.decode(&nodes[i])
		if err != nil {
			return nil, fmt.Errorf("decode Monty node %d: %w", i, err)
		}
		g = append(g, value)
	}
	return g, nil
}

func (g decodedGraph) at(id uint32) (Value, error) {
	if uint64(id) >= uint64(len(g)) {
		return Value{}, fmt.Errorf("invalid graph reference %d with %d nodes", id, len(g))
	}
	return g[id], nil
}

func (g decodedGraph) items(ids []uint32) ([]Value, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	values := make([]Value, len(ids))
	for i, id := range ids {
		v, err := g.at(id)
		if err != nil {
			return nil, err
		}
		values[i] = v
	}
	return values, nil
}

func (g decodedGraph) pairs(ids [][2]uint32) (Dict, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	pairs := make(Dict, len(ids))
	for i, id := range ids {
		key, err := g.at(id[0])
		if err != nil {
			return nil, err
		}
		value, err := g.at(id[1])
		if err != nil {
			return nil, err
		}
		pairs[i] = Pair{Key: key, Value: value}
	}
	return pairs, nil
}

func (value wireValue) toPublic() (Value, error) {
	if len(value.Nodes) == 1 && value.Root == 0 {
		// A solitary node has no valid child references.
		return decodedGraph(nil).decode(&value.Nodes[0])
	}
	g, err := decodeGraph(value.Nodes)
	if err != nil {
		return Value{}, err
	}
	return g.at(value.Root)
}

func (call *wireCallArgs) toPublic() ([]Value, Dict, error) {
	if call == nil {
		return nil, nil, fmt.Errorf("missing Monty call arguments")
	}
	g, err := decodeGraph(call.Nodes)
	if err != nil {
		return nil, nil, err
	}
	args, err := g.items(call.Args)
	if err != nil {
		return nil, nil, err
	}
	kwargs, err := g.pairs(call.Kwargs)
	return args, kwargs, err
}

func number(n *float64) float64 {
	if n == nil {
		return 0
	}
	return *n
}

func (g decodedGraph) decode(node *wireNode) (Value, error) {
	switch node.Kind {
	case wireValueNone:
		return None(), nil
	case wireValueEllipsis:
		return Ellipsis(), nil
	case wireValueNotImplemented:
		return NotImplemented(), nil
	case wireValueBool:
		return Bool(node.Bool), nil
	case wireValueInt:
		return Int(node.Int), nil
	case wireValueBigInt:
		n, ok := new(big.Int).SetString(node.BigInt, 10)
		if !ok {
			return Value{}, fmt.Errorf("invalid bigint %q", node.BigInt)
		}
		return BigInt(n), nil
	case wireValueFloat:
		return Float(number(node.Float)), nil
	case wireValueComplex:
		return Complex(complex(number(node.Float), number(node.Imag))), nil
	case wireValueDecimal:
		return DecimalValue(Decimal(node.String)), nil
	case wireValueString:
		return String(node.String), nil
	case wireValueBytes:
		return aggregate(valueKindBytes, node.Bytes), nil
	case wireValueList, wireValueTuple, wireValueSet, wireValueFrozenSet, wireValueNamedTuple:
		items, err := g.items(node.Items)
		if err != nil {
			return Value{}, err
		}
		switch node.Kind {
		case wireValueList:
			return aggregate(valueKindList, items), nil
		case wireValueTuple:
			return aggregate(valueKindTuple, Tuple(items)), nil
		case wireValueSet:
			return aggregate(valueKindSet, Set(items)), nil
		case wireValueFrozenSet:
			return aggregate(valueKindFrozenSet, FrozenSet(items)), nil
		}
		if len(node.FieldNames) != len(items) {
			return Value{}, fmt.Errorf("named tuple fields and values differ in length")
		}
		return aggregate(valueKindNamedTuple, NamedTuple{TypeName: node.TypeName, FieldNames: node.FieldNames, Values: items}), nil
	case wireValueDict, wireValueClass, wireValueInstance, wireValueModule:
		attrs, err := g.pairs(node.Pairs)
		if err != nil {
			return Value{}, err
		}
		if node.Kind == wireValueDict {
			return aggregate(valueKindDict, attrs), nil
		}
		if node.ID == "" {
			return Value{}, fmt.Errorf("missing object ID")
		}
		switch node.Kind {
		case wireValueClass:
			return aggregate(valueKindClass, Class{Name: node.Name, ID: node.ID, HostDefined: node.HostDefined, IsDataclass: node.IsDataclass, Attrs: attrs, Equality: node.Equality, EqualityFields: node.EqualityFields, Hash: node.Hash, HashFields: node.HashFields}), nil
		case wireValueModule:
			return aggregate(valueKindModule, Module{Name: node.Name, ID: node.ID, Attrs: attrs}), nil
		}
		if node.Class == nil {
			return Value{}, fmt.Errorf("missing class reference")
		}
		class, err := g.at(*node.Class)
		if err != nil {
			return Value{}, err
		}
		c, ok := class.Class()
		if !ok {
			return Value{}, fmt.Errorf("instance references a %s instead of a class", class.Kind())
		}
		return aggregate(valueKindInstance, Instance{Class: c, ID: node.ID, Attrs: attrs}), nil
	case wireValueException:
		return ExceptionValue(Exception{Type: node.ExcType, Arg: node.Arg}), nil
	case wireValuePath:
		return PathValue(Path(node.String)), nil
	case wireValueFunction:
		return FunctionValue(Function{Name: node.Name, Docstring: node.Docstring, Async: node.Async}), nil
	case wireValueRepr:
		return ReprValue(node.String), nil
	case wireValueCycle:
		return CycleValue(node.String), nil
	case wireValueDate:
		return DateValue(Date{Year: node.Year, Month: node.Month, Day: node.Day}), nil
	case wireValueDateTime:
		return DateTimeValue(DateTime{Year: node.Year, Month: node.Month, Day: node.Day, Hour: node.Hour, Minute: node.Minute, Second: node.Second, Microsecond: node.Microsecond, OffsetSeconds: node.OffsetSecs, TimezoneName: node.TimezoneName}), nil
	case wireValueTime:
		return TimeValue(Time{Hour: node.Hour, Minute: node.Minute, Second: node.Second, Microsecond: node.Microsecond, OffsetSeconds: node.OffsetSecs, TimezoneName: node.TimezoneName, Fold: node.Fold}), nil
	case wireValueTimeDelta:
		return TimeDeltaValue(TimeDelta{Days: node.Days, Seconds: node.Seconds, Microseconds: node.Microseconds}), nil
	case wireValueTimeZone:
		return TimeZoneValue(TimeZone{OffsetSeconds: node.Days, Name: node.TimezoneName}), nil
	case wireValueType:
		return TypeValue(Type{Name: node.TypeName}), nil
	case wireValueBuiltinFunction:
		return BuiltinFunctionValue(BuiltinFunction{Name: node.Name}), nil
	case wireValueFileHandle:
		return FileHandleValue(FileHandle{Path: Path(node.String), Mode: node.FileMode, Position: node.Position}), nil
	default:
		return Value{}, fmt.Errorf("unknown wire value kind %d", node.Kind)
	}
}
