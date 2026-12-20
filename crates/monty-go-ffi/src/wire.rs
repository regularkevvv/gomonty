//! Binary wire types used at the Rust/Go boundary.
//!
//! These types are serialized with MessagePack on the hot path so the Go
//! wrapper can avoid JSON decoding for every start/resume/complete step. Error
//! summaries remain JSON because they are not performance-sensitive and are
//! exposed for formatting/debugging.

// Serde's `skip_serializing_if` callbacks receive fields by reference, even
// for small Copy scalars.
#![allow(clippy::trivially_copy_pass_by_ref)]

use std::{collections::BTreeMap, time::Duration};

use monty_types::{
    CallArgs, ExcType, FileMode, ModuleFile, MontyComplex, MontyDate, MontyDateTime,
    MontyException, MontyFileHandle, MontyObject, MontyTime, MontyTimeDelta, MontyTimeZone,
    MontyType, MontyUuid, NamedZone, ResourceLimits, SourceRange, StackFrame, TypeCheckingFormat,
    unstable::{self, ClassEq, ClassHash, ClassTypeNode, MontyGraph, MontyNode, NodeId},
};
use num_bigint::BigInt;
use serde::{Deserialize, Serialize};

/// Current schema version for the Go FFI.
pub const WIRE_VERSION: u32 = 2;

pub const WIRE_VALUE_NONE: u8 = 0;
pub const WIRE_VALUE_ELLIPSIS: u8 = 1;
pub const WIRE_VALUE_BOOL: u8 = 2;
pub const WIRE_VALUE_INT: u8 = 3;
pub const WIRE_VALUE_BIG_INT: u8 = 4;
pub const WIRE_VALUE_FLOAT: u8 = 5;
pub const WIRE_VALUE_STRING: u8 = 6;
pub const WIRE_VALUE_BYTES: u8 = 7;
pub const WIRE_VALUE_LIST: u8 = 8;
pub const WIRE_VALUE_TUPLE: u8 = 9;
pub const WIRE_VALUE_NAMED_TUPLE: u8 = 10;
pub const WIRE_VALUE_DICT: u8 = 11;
pub const WIRE_VALUE_SET: u8 = 12;
pub const WIRE_VALUE_FROZEN_SET: u8 = 13;
pub const WIRE_VALUE_EXCEPTION: u8 = 14;
pub const WIRE_VALUE_PATH: u8 = 15;
// 16 was the v1 dataclass. Classes and instances now have distinct IDs.
pub const WIRE_VALUE_FUNCTION: u8 = 17;
pub const WIRE_VALUE_REPR: u8 = 18;
pub const WIRE_VALUE_CYCLE: u8 = 19;
pub const WIRE_VALUE_DATE: u8 = 20;
pub const WIRE_VALUE_DATETIME: u8 = 21;
pub const WIRE_VALUE_TIMEDELTA: u8 = 22;
pub const WIRE_VALUE_TIMEZONE: u8 = 23;
pub const WIRE_VALUE_TYPE: u8 = 24;
pub const WIRE_VALUE_BUILTIN_FUNCTION: u8 = 25;
pub const WIRE_VALUE_FILE_HANDLE: u8 = 26;
pub const WIRE_VALUE_NOT_IMPLEMENTED: u8 = 27;
pub const WIRE_VALUE_COMPLEX: u8 = 28;
pub const WIRE_VALUE_DECIMAL: u8 = 29;
pub const WIRE_VALUE_TIME: u8 = 30;
pub const WIRE_VALUE_CLASS: u8 = 31;
pub const WIRE_VALUE_INSTANCE: u8 = 32;
pub const WIRE_VALUE_MODULE: u8 = 33;

pub const WIRE_CALL_RESULT_RETURN: u8 = 0;
pub const WIRE_CALL_RESULT_EXCEPTION: u8 = 1;
pub const WIRE_CALL_RESULT_PENDING: u8 = 2;
pub const WIRE_CALL_RESULT_NOT_HANDLED: u8 = 3;
pub const WIRE_CALL_RESULT_NOT_FOUND: u8 = 4;
pub const WIRE_CALL_RESULT_MODULE_FILE: u8 = 5;

pub const WIRE_LOOKUP_RESULT_VALUE: u8 = 0;
pub const WIRE_LOOKUP_RESULT_UNDEFINED: u8 = 1;
pub const WIRE_LOOKUP_RESULT_EXCEPTION: u8 = 2;

pub const WIRE_PROGRESS_FUNCTION_CALL: u8 = 0;
pub const WIRE_PROGRESS_NAME_LOOKUP: u8 = 1;
pub const WIRE_PROGRESS_FUTURE: u8 = 2;
pub const WIRE_PROGRESS_COMPLETE: u8 = 3;

pub const WIRE_PRINT_STDOUT: u8 = 0;
pub const WIRE_PRINT_STDERR: u8 = 1;

// Keep Monty's post-order graph flat in both directions. Expanding shared
// children into recursive values can turn a small worker response into an
// exponential allocation in the host.
#[derive(Debug, Clone, Serialize, Deserialize)]
pub struct WireValue {
    nodes: Vec<WireNode>,
    root: NodeId,
}

impl WireValue {
    pub fn from_monty(value: &MontyObject) -> Self {
        let (graph, root) = unstable::graph_parts(value);
        Self {
            nodes: encode_nodes(graph),
            root,
        }
    }

    pub fn into_monty(self) -> Result<MontyObject, String> {
        let nodes = self
            .nodes
            .into_iter()
            .map(WireNode::into_node)
            .collect::<Result<Vec<_>, _>>()?;
        let graph = MontyGraph::from_nodes(nodes).map_err(|e| e.to_string())?;
        unstable::object_from_graph(graph, self.root).map_err(|e| e.to_string())
    }
}

#[derive(Debug, Clone, Serialize, Deserialize)]
pub struct WireCallArgs {
    nodes: Vec<WireNode>,
    args: Vec<NodeId>,
    kwargs: Vec<(NodeId, NodeId)>,
}

impl WireCallArgs {
    pub fn from_monty(args: &CallArgs) -> Self {
        let (graph, args, kwargs) = unstable::call_args_parts(args);
        Self {
            nodes: encode_nodes(graph),
            args: args.to_vec(),
            kwargs: kwargs.to_vec(),
        }
    }
}

fn encode_nodes(graph: &MontyGraph) -> Vec<WireNode> {
    graph.nodes().iter().map(WireNode::from_node).collect()
}

#[derive(Debug, Clone, Serialize, Deserialize, Default)]
#[expect(
    clippy::struct_excessive_bools,
    reason = "fields belong to independent MessagePack variants"
)]
struct WireNode {
    pub kind: u8,
    #[serde(default, skip_serializing_if = "is_false")]
    pub bool: bool,
    #[serde(default, skip_serializing_if = "is_zero_i64", rename = "int")]
    pub int_value: i64,
    #[serde(default, skip_serializing_if = "String::is_empty", rename = "big_int")]
    pub big_int: String,
    #[serde(default, skip_serializing_if = "is_zero_f64", rename = "float")]
    pub float_value: f64,
    #[serde(default, skip_serializing_if = "String::is_empty", rename = "string")]
    pub string_value: String,
    #[serde(default, with = "serde_bytes", skip_serializing_if = "Vec::is_empty")]
    pub bytes: Vec<u8>,
    #[serde(default, skip_serializing_if = "Vec::is_empty")]
    pub items: Vec<NodeId>,
    #[serde(
        default,
        skip_serializing_if = "String::is_empty",
        rename = "type_name"
    )]
    pub type_name: String,
    #[serde(default, skip_serializing_if = "Vec::is_empty", rename = "field_names")]
    pub field_names: Vec<String>,
    #[serde(default, skip_serializing_if = "Vec::is_empty")]
    pub pairs: Vec<(NodeId, NodeId)>,
    #[serde(default, skip_serializing_if = "String::is_empty", rename = "exc_type")]
    pub exc_type: String,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub arg: Option<String>,
    #[serde(default, skip_serializing_if = "String::is_empty")]
    pub name: String,
    #[serde(default, skip_serializing_if = "String::is_empty")]
    pub id: String,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub class: Option<NodeId>,
    #[serde(default, skip_serializing_if = "is_false")]
    pub host_defined: bool,
    #[serde(default, skip_serializing_if = "is_false")]
    pub is_dataclass: bool,
    #[serde(default, skip_serializing_if = "String::is_empty")]
    pub eq: String,
    #[serde(default, skip_serializing_if = "Vec::is_empty")]
    pub eq_fields: Vec<String>,
    #[serde(default, skip_serializing_if = "String::is_empty")]
    pub hash: String,
    #[serde(default, skip_serializing_if = "Vec::is_empty")]
    pub hash_fields: Vec<String>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub docstring: Option<String>,
    #[serde(default, skip_serializing_if = "is_false")]
    pub is_async: bool,
    #[serde(default, skip_serializing_if = "is_zero_f64")]
    pub imag: f64,
    #[serde(default, skip_serializing_if = "is_zero_u8")]
    pub fold: u8,
    #[serde(
        default,
        skip_serializing_if = "String::is_empty",
        rename = "file_mode"
    )]
    pub file_mode: String,
    #[serde(default, skip_serializing_if = "is_zero_u64")]
    pub position: u64,
    #[serde(default, skip_serializing_if = "is_zero_i32")]
    pub year: i32,
    #[serde(default, skip_serializing_if = "is_zero_u8")]
    pub month: u8,
    #[serde(default, skip_serializing_if = "is_zero_u8")]
    pub day: u8,
    #[serde(default, skip_serializing_if = "is_zero_u8")]
    pub hour: u8,
    #[serde(default, skip_serializing_if = "is_zero_u8")]
    pub minute: u8,
    #[serde(default, skip_serializing_if = "is_zero_u8")]
    pub second: u8,
    #[serde(default, skip_serializing_if = "is_zero_u32")]
    pub microsecond: u32,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub offset_seconds: Option<i32>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub timezone_name: Option<String>,
    #[serde(default, skip_serializing_if = "is_zero_i32")]
    pub days: i32,
    #[serde(default, skip_serializing_if = "is_zero_i32")]
    pub seconds: i32,
    #[serde(default, skip_serializing_if = "is_zero_i32")]
    pub microseconds: i32,
}

fn parse_id(id: &str) -> Result<MontyUuid, String> {
    MontyUuid::parse(id).ok_or_else(|| format!("invalid Monty object UUID: {id}"))
}

impl WireNode {
    fn from_node(node: &MontyNode) -> Self {
        use MontyNode as Node;

        let mut wire = Self::default();
        wire.kind = match node {
            Node::None => WIRE_VALUE_NONE,
            Node::Ellipsis => WIRE_VALUE_ELLIPSIS,
            Node::NotImplemented => WIRE_VALUE_NOT_IMPLEMENTED,
            Node::Bool(value) => {
                wire.bool = *value;
                WIRE_VALUE_BOOL
            }
            Node::Int(value) => {
                wire.int_value = *value;
                WIRE_VALUE_INT
            }
            Node::BigInt(value) => {
                wire.big_int = value.to_string();
                WIRE_VALUE_BIG_INT
            }
            Node::Float(value) => {
                wire.float_value = *value;
                WIRE_VALUE_FLOAT
            }
            Node::Complex(value) => {
                wire.float_value = value.real;
                wire.imag = value.imag;
                WIRE_VALUE_COMPLEX
            }
            Node::String(value) => {
                wire.string_value.clone_from(value);
                WIRE_VALUE_STRING
            }
            Node::Decimal(value) => {
                wire.string_value.clone_from(value);
                WIRE_VALUE_DECIMAL
            }
            Node::Bytes(value) => {
                wire.bytes.clone_from(value);
                WIRE_VALUE_BYTES
            }
            Node::List(items) => {
                wire.items.clone_from(items);
                WIRE_VALUE_LIST
            }
            Node::Tuple(items) => {
                wire.items.clone_from(items);
                WIRE_VALUE_TUPLE
            }
            Node::Set(items) => {
                wire.items.clone_from(items);
                WIRE_VALUE_SET
            }
            Node::FrozenSet(items) => {
                wire.items.clone_from(items);
                WIRE_VALUE_FROZEN_SET
            }
            Node::NamedTuple {
                type_name,
                field_names,
                values,
            } => {
                wire.type_name.clone_from(type_name);
                wire.field_names.clone_from(field_names);
                wire.items.clone_from(values);
                WIRE_VALUE_NAMED_TUPLE
            }
            Node::Dict(pairs) => {
                wire.pairs.clone_from(pairs);
                WIRE_VALUE_DICT
            }
            Node::Exception { exc_type, arg } => {
                wire.exc_type = exc_type.to_string();
                wire.arg.clone_from(arg);
                WIRE_VALUE_EXCEPTION
            }
            Node::Path(value) => {
                wire.string_value.clone_from(value);
                WIRE_VALUE_PATH
            }
            Node::ClassType(class) => {
                wire.name.clone_from(&class.name);
                wire.id = class.id.to_string();
                wire.host_defined = class.host_defined;
                wire.is_dataclass = class.is_dataclass;
                wire.pairs.clone_from(&class.attrs);
                match class.eq {
                    ClassEq::Identity => "identity",
                    ClassEq::Fields(_) => "fields",
                    ClassEq::Custom => "custom",
                }
                .clone_into(&mut wire.eq);
                wire.eq_fields = class.eq.field_names().to_vec();
                match class.hash {
                    ClassHash::Identity => "identity",
                    ClassHash::Fields(_) => "fields",
                    ClassHash::Custom => "custom",
                    ClassHash::Unhashable => "unhashable",
                }
                .clone_into(&mut wire.hash);
                wire.hash_fields = class.hash.field_names().to_vec();
                WIRE_VALUE_CLASS
            }
            Node::ClassInstance {
                class_type,
                instance_id,
                attrs,
            } => {
                wire.class = Some(*class_type);
                wire.id = instance_id.to_string();
                wire.pairs.clone_from(attrs);
                WIRE_VALUE_INSTANCE
            }
            Node::Module { name, id, attrs } => {
                wire.name.clone_from(name);
                wire.id = id.to_string();
                wire.pairs.clone_from(attrs);
                WIRE_VALUE_MODULE
            }
            Node::Function {
                name,
                docstring,
                is_async,
            } => {
                wire.name.clone_from(name);
                wire.docstring.clone_from(docstring);
                wire.is_async = *is_async;
                WIRE_VALUE_FUNCTION
            }
            Node::Repr(value) => {
                wire.string_value.clone_from(value);
                WIRE_VALUE_REPR
            }
            Node::Cycle(value) => {
                wire.string_value.clone_from(value);
                WIRE_VALUE_CYCLE
            }
            Node::Date(date) => {
                wire.year = date.year;
                wire.month = date.month;
                wire.day = date.day;
                WIRE_VALUE_DATE
            }
            Node::DateTime(dt) => {
                wire.year = dt.year;
                wire.month = dt.month;
                wire.day = dt.day;
                wire.hour = dt.hour;
                wire.minute = dt.minute;
                wire.second = dt.second;
                wire.microsecond = dt.microsecond;
                wire.offset_seconds = dt.offset_seconds;
                wire.timezone_name.clone_from(&dt.timezone_name);
                WIRE_VALUE_DATETIME
            }
            Node::Time(t) => {
                wire.hour = t.hour;
                wire.minute = t.minute;
                wire.second = t.second;
                wire.microsecond = t.microsecond;
                wire.offset_seconds = t.offset_seconds;
                wire.timezone_name.clone_from(&t.timezone_name);
                wire.fold = t.fold;
                WIRE_VALUE_TIME
            }
            Node::TimeDelta(delta) => {
                wire.days = delta.days;
                wire.seconds = delta.seconds;
                wire.microseconds = delta.microseconds;
                WIRE_VALUE_TIMEDELTA
            }
            Node::TimeZone(tz) => {
                wire.days = tz.offset_seconds;
                wire.timezone_name.clone_from(&tz.name);
                WIRE_VALUE_TIMEZONE
            }
            Node::Type(value) => {
                value.name().clone_into(&mut wire.type_name);
                WIRE_VALUE_TYPE
            }
            Node::BuiltinFunction(value) => {
                wire.name = value.to_string();
                WIRE_VALUE_BUILTIN_FUNCTION
            }
            Node::FileHandle(value) => {
                wire.string_value.clone_from(&value.path);
                value.mode.as_str().clone_into(&mut wire.file_mode);
                wire.position = value.position;
                WIRE_VALUE_FILE_HANDLE
            }
        };
        wire
    }

    fn into_node(self) -> Result<MontyNode, String> {
        use MontyNode as Node;

        Ok(match self.kind {
            WIRE_VALUE_NONE => Node::None,
            WIRE_VALUE_ELLIPSIS => Node::Ellipsis,
            WIRE_VALUE_NOT_IMPLEMENTED => Node::NotImplemented,
            WIRE_VALUE_BOOL => Node::Bool(self.bool),
            WIRE_VALUE_INT => Node::Int(self.int_value),
            WIRE_VALUE_BIG_INT => Node::BigInt(
                self.big_int
                    .parse::<BigInt>()
                    .map_err(|e| format!("invalid bigint: {e}"))?,
            ),
            WIRE_VALUE_FLOAT => Node::Float(self.float_value),
            WIRE_VALUE_COMPLEX => Node::Complex(MontyComplex {
                real: self.float_value,
                imag: self.imag,
            }),
            WIRE_VALUE_STRING => Node::String(self.string_value),
            WIRE_VALUE_DECIMAL => Node::Decimal(self.string_value),
            WIRE_VALUE_BYTES => Node::Bytes(self.bytes),
            WIRE_VALUE_LIST => Node::List(self.items),
            WIRE_VALUE_TUPLE => Node::Tuple(self.items),
            WIRE_VALUE_NAMED_TUPLE => {
                if self.field_names.len() != self.items.len() {
                    return Err("named tuple fields and values differ in length".to_owned());
                }
                Node::NamedTuple {
                    type_name: self.type_name,
                    field_names: self.field_names,
                    values: self.items,
                }
            }
            WIRE_VALUE_DICT => Node::Dict(self.pairs),
            WIRE_VALUE_SET => Node::Set(self.items),
            WIRE_VALUE_FROZEN_SET => Node::FrozenSet(self.items),
            WIRE_VALUE_EXCEPTION => Node::Exception {
                exc_type: self
                    .exc_type
                    .parse()
                    .map_err(|_| format!("unknown exception type: {}", self.exc_type))?,
                arg: self.arg,
            },
            WIRE_VALUE_PATH => Node::Path(self.string_value),
            WIRE_VALUE_CLASS => Node::ClassType(Box::new(ClassTypeNode {
                name: self.name,
                id: parse_id(&self.id)?,
                host_defined: self.host_defined,
                is_dataclass: self.is_dataclass,
                attrs: self.pairs,
                eq: match self.eq.as_str() {
                    "" | "identity" => ClassEq::Identity,
                    "fields" => ClassEq::Fields(self.eq_fields),
                    "custom" => ClassEq::Custom,
                    other => return Err(format!("unknown class equality mode: {other}")),
                },
                hash: match self.hash.as_str() {
                    "" | "identity" => ClassHash::Identity,
                    "fields" => ClassHash::Fields(self.hash_fields),
                    "custom" => ClassHash::Custom,
                    "unhashable" => ClassHash::Unhashable,
                    other => return Err(format!("unknown class hash mode: {other}")),
                },
            })),
            WIRE_VALUE_INSTANCE => Node::ClassInstance {
                class_type: self
                    .class
                    .ok_or_else(|| "missing class reference".to_owned())?,
                instance_id: parse_id(&self.id)?,
                attrs: self.pairs,
            },
            WIRE_VALUE_MODULE => Node::Module {
                name: self.name,
                id: parse_id(&self.id)?,
                attrs: self.pairs,
            },
            WIRE_VALUE_FUNCTION => Node::Function {
                name: self.name,
                docstring: self.docstring,
                is_async: self.is_async,
            },
            WIRE_VALUE_REPR => return Err("repr values cannot be used as Monty inputs".to_owned()),
            WIRE_VALUE_CYCLE => {
                return Err("cycle placeholders cannot be used as Monty inputs".to_owned());
            }
            WIRE_VALUE_DATE => Node::Date(MontyDate {
                year: self.year,
                month: self.month,
                day: self.day,
            }),
            WIRE_VALUE_DATETIME => Node::DateTime(MontyDateTime {
                year: self.year,
                month: self.month,
                day: self.day,
                hour: self.hour,
                minute: self.minute,
                second: self.second,
                microsecond: self.microsecond,
                offset_seconds: self.offset_seconds,
                timezone_name: self.timezone_name,
            }),
            WIRE_VALUE_TIME => Node::Time(MontyTime {
                hour: self.hour,
                minute: self.minute,
                second: self.second,
                microsecond: self.microsecond,
                offset_seconds: self.offset_seconds,
                timezone_name: self.timezone_name,
                fold: self.fold,
            }),
            WIRE_VALUE_TIMEDELTA => Node::TimeDelta(MontyTimeDelta {
                days: self.days,
                seconds: self.seconds,
                microseconds: self.microseconds,
            }),
            WIRE_VALUE_TIMEZONE => Node::TimeZone(MontyTimeZone {
                offset_seconds: self.days,
                name: self.timezone_name,
            }),
            WIRE_VALUE_TYPE => Node::Type(
                MontyType::from_type_name(&self.type_name)
                    .ok_or_else(|| format!("unknown Monty type: {}", self.type_name))?,
            ),
            WIRE_VALUE_BUILTIN_FUNCTION => Node::BuiltinFunction(
                self.name
                    .parse()
                    .map_err(|_| format!("unknown builtin function: {}", self.name))?,
            ),
            WIRE_VALUE_FILE_HANDLE => Node::FileHandle(MontyFileHandle {
                path: self.string_value,
                mode: self
                    .file_mode
                    .parse::<FileMode>()
                    .map_err(|e| format!("invalid file mode: {e}"))?,
                position: self.position,
            }),
            other => return Err(format!("unknown wire value kind: {other}")),
        })
    }
}

fn type_check_format<'de, D: serde::Deserializer<'de>>(
    deserializer: D,
) -> Result<TypeCheckingFormat, D::Error> {
    let name = String::deserialize(deserializer)?;
    TypeCheckingFormat::from_name(&name).map_err(serde::de::Error::custom)
}

#[derive(Debug, Clone, Default, Serialize, Deserialize)]
pub struct WireCompileOptions {
    #[serde(default = "default_wire_version")]
    pub version: u32,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub script_name: Option<String>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub timezone: Option<NamedZone>,
    #[serde(default, skip_serializing_if = "is_false")]
    pub use_system_clock: bool,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub inputs: Option<Vec<String>>,
    #[serde(default, skip_serializing_if = "is_false")]
    pub type_check: bool,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub type_check_stubs: Option<String>,
    #[serde(default, deserialize_with = "type_check_format")]
    pub type_check_format: TypeCheckingFormat,
    #[serde(default, skip_serializing_if = "is_false")]
    pub type_check_color: bool,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub assert_message_annotations: Option<u32>,
}

#[derive(Debug, Clone, Default, Serialize, Deserialize)]
pub struct WireResourceLimits {
    #[serde(default = "default_wire_version")]
    pub version: u32,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub max_allocations: Option<usize>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub max_feed_duration_ns: Option<u64>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub max_turn_duration_ns: Option<u64>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub max_suspensions: Option<usize>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub max_total_sleep_ns: Option<u64>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub max_memory: Option<usize>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub gc_interval: Option<usize>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub max_recursion_depth: Option<usize>,
}

impl From<WireResourceLimits> for ResourceLimits {
    fn from(value: WireResourceLimits) -> Self {
        let defaults = Self::default();
        Self {
            max_feed_duration: value.max_feed_duration_ns.map(Duration::from_nanos),
            max_turn_duration: value.max_turn_duration_ns.map(Duration::from_nanos),
            max_total_sleep: value.max_total_sleep_ns.map(Duration::from_nanos),
            max_memory: value.max_memory,
            gc_interval: value.gc_interval,
            max_recursion_depth: value
                .max_recursion_depth
                .unwrap_or(defaults.max_recursion_depth),
            max_suspensions: value.max_suspensions.unwrap_or(defaults.max_suspensions),
        }
    }
}

#[derive(Debug, Clone, Default, Serialize, Deserialize)]
pub struct WireStartOptions {
    #[serde(default = "default_wire_version")]
    pub version: u32,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub cwd: Option<String>,
    #[serde(default, skip_serializing_if = "BTreeMap::is_empty")]
    pub inputs: BTreeMap<String, WireValue>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub limits: Option<WireResourceLimits>,
}

#[derive(Debug, Clone, Default, Serialize, Deserialize)]
pub struct WireReplOptions {
    #[serde(default = "default_wire_version")]
    pub version: u32,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub script_name: Option<String>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub timezone: Option<NamedZone>,
    #[serde(default, skip_serializing_if = "is_false")]
    pub use_system_clock: bool,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub limits: Option<WireResourceLimits>,
    #[serde(default, skip_serializing_if = "is_false")]
    pub type_check: bool,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub type_check_stubs: Option<String>,
    #[serde(default, deserialize_with = "type_check_format")]
    pub type_check_format: TypeCheckingFormat,
    #[serde(default, skip_serializing_if = "is_false")]
    pub type_check_color: bool,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub assert_message_annotations: Option<u32>,
}

#[derive(Debug, Clone, Default, Serialize, Deserialize)]
pub struct WireFeedOptions {
    #[serde(default = "default_wire_version")]
    pub version: u32,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub cwd: Option<String>,
    #[serde(default, skip_serializing_if = "BTreeMap::is_empty")]
    pub inputs: BTreeMap<String, WireValue>,
    #[serde(default, skip_serializing_if = "is_false")]
    pub skip_type_check: bool,
}

#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
pub struct WirePrint {
    pub stream: u8,
    pub text: String,
}

#[derive(Debug, Clone, Default, Serialize, Deserialize)]
pub struct WireCallResult {
    pub kind: u8,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub module_file: Option<ModuleFile>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub value: Option<WireValue>,
    #[serde(default, skip_serializing_if = "String::is_empty", rename = "exc_type")]
    pub exc_type: String,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub arg: Option<String>,
}

#[derive(Debug, Clone, Default, Serialize, Deserialize)]
pub struct WireLookupResult {
    pub kind: u8,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub value: Option<WireValue>,
    #[serde(default, skip_serializing_if = "String::is_empty")]
    pub exc_type: String,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub arg: Option<String>,
}

#[derive(Debug, Clone, Default, Serialize, Deserialize)]
pub struct WireFutureResults {
    #[serde(default = "default_wire_version")]
    pub version: u32,
    #[serde(default, skip_serializing_if = "BTreeMap::is_empty")]
    pub results: BTreeMap<u32, WireCallResult>,
}

#[derive(Debug, Clone, Default, Serialize, Deserialize)]
pub struct WireProgressPayload {
    pub variant: u8,
    #[serde(default = "default_wire_version")]
    pub version: u32,
    #[serde(default, skip_serializing_if = "String::is_empty")]
    pub script_name: String,
    #[serde(default, skip_serializing_if = "is_false")]
    pub is_repl: bool,
    #[serde(default, skip_serializing_if = "is_false")]
    pub is_os_function: bool,
    #[serde(default, skip_serializing_if = "String::is_empty")]
    pub function_name: String,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub call: Option<WireCallArgs>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub object_id: Option<String>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub position: Option<SourceRange>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub sleep_ns: Option<i64>,
    #[serde(default, skip_serializing_if = "is_false")]
    pub allow_eager_await: bool,
    #[serde(default, skip_serializing_if = "is_zero_u32")]
    pub call_id: u32,
    #[serde(default, skip_serializing_if = "String::is_empty")]
    pub variable_name: String,
    #[serde(default, skip_serializing_if = "Vec::is_empty")]
    pub pending_call_ids: Vec<u32>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub output: Option<WireValue>,
}

#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
pub struct WireFrame {
    pub filename: String,
    pub line: u32,
    pub column: u32,
    pub end_line: u32,
    pub end_column: u32,
    pub function_name: Option<String>,
    pub source_line: Option<String>,
}

impl From<&StackFrame> for WireFrame {
    fn from(value: &StackFrame) -> Self {
        Self {
            filename: value.filename.clone(),
            line: value.start.line,
            column: value.start.column,
            end_line: value.end.line,
            end_column: value.end.column,
            function_name: value.frame_name.clone(),
            source_line: value.preview_line.as_deref().map(ToOwned::to_owned),
        }
    }
}

#[derive(Debug, Clone, Serialize, Deserialize)]
pub struct WireErrorSummary {
    #[serde(default = "default_wire_version")]
    pub version: u32,
    pub kind: String,
    pub type_name: String,
    pub message: String,
    #[serde(default)]
    pub traceback: Vec<WireFrame>,
}

impl WireErrorSummary {
    #[must_use]
    pub fn from_exception(error: &MontyException) -> Self {
        let kind = if error.exc_type() == ExcType::SyntaxError {
            "syntax"
        } else {
            "runtime"
        };
        Self {
            version: WIRE_VERSION,
            kind: kind.to_owned(),
            type_name: error.exc_type().to_string(),
            message: error.message().unwrap_or_default().to_owned(),
            traceback: error.traceback().iter().map(WireFrame::from).collect(),
        }
    }
}

#[must_use]
pub const fn default_wire_version() -> u32 {
    WIRE_VERSION
}

const fn is_false(value: &bool) -> bool {
    !*value
}

const fn is_zero_u32(value: &u32) -> bool {
    *value == 0
}

const fn is_zero_u64(value: &u64) -> bool {
    *value == 0
}

const fn is_zero_i64(value: &i64) -> bool {
    *value == 0
}

fn is_zero_f64(value: &f64) -> bool {
    value.to_bits() == 0
}

const fn is_zero_i32(value: &i32) -> bool {
    *value == 0
}

const fn is_zero_u8(value: &u8) -> bool {
    *value == 0
}

#[cfg(test)]
mod tests {
    use num_bigint::BigInt;

    use super::{
        WIRE_VALUE_BUILTIN_FUNCTION, WIRE_VALUE_CLASS, WIRE_VALUE_CYCLE, WIRE_VALUE_FILE_HANDLE,
        WireNode, WireValue,
    };
    use monty_types::{
        BuiltinsFunctions, ExcType, FileMode, MontyDate, MontyDateTime, MontyFileHandle,
        MontyObject, MontyTime, MontyTimeDelta, MontyTimeZone, MontyUuid,
        unstable::{self, MontyNode, NodeId},
    };

    #[test]
    fn wire_value_round_trips_nested_dicts() {
        let original = MontyObject::dict(vec![
            (
                MontyObject::string("numbers".to_owned()),
                MontyObject::list(vec![
                    MontyObject::int(1),
                    MontyObject::bigint(BigInt::from(1_u64) << 80),
                ]),
            ),
            (
                MontyObject::string("path".to_owned()),
                MontyObject::path("/tmp/example.txt".to_owned()),
            ),
        ]);

        let decoded = WireValue::from_monty(&original)
            .into_monty()
            .expect("wire value should round-trip");
        assert_eq!(decoded, original);
    }

    #[test]
    fn wire_value_round_trips_dataclasses() {
        let class = MontyObject::class_type("Config", MontyUuid::from_u128(7), true, true, []);
        let original = MontyObject::class_instance(
            class,
            MontyUuid::from_u128(9),
            [
                (MontyObject::string("enabled"), MontyObject::bool(true)),
                (
                    MontyObject::string("path"),
                    MontyObject::path("/config.json"),
                ),
            ],
        );

        let decoded = WireValue::from_monty(&original)
            .into_monty()
            .expect("dataclass should round-trip");
        assert_eq!(decoded, original);
    }

    #[test]
    fn wire_value_rejects_repr_inputs() {
        let error = WireNode {
            kind: super::WIRE_VALUE_REPR,
            string_value: "<object repr>".to_owned(),
            ..WireNode::default()
        }
        .into_node()
        .expect_err("repr values must be rejected");
        assert_eq!(error, "repr values cannot be used as Monty inputs");
    }

    #[test]
    fn wire_value_round_trips_exceptions() {
        let original = MontyObject::exception(ExcType::RuntimeError, Some("boom".to_owned()));

        let decoded = WireValue::from_monty(&original)
            .into_monty()
            .expect("exceptions should round-trip");
        assert_eq!(decoded, original);
    }

    #[test]
    fn wire_value_round_trips_date() {
        let original = MontyObject::date(MontyDate {
            year: 2026,
            month: 3,
            day: 29,
        });

        let decoded = WireValue::from_monty(&original)
            .into_monty()
            .expect("date should round-trip");
        assert_eq!(decoded, original);
    }

    #[test]
    fn wire_value_round_trips_datetime() {
        let original = MontyObject::datetime(MontyDateTime {
            year: 2026,
            month: 3,
            day: 29,
            hour: 14,
            minute: 30,
            second: 45,
            microsecond: 123_456,
            offset_seconds: Some(3600),
            timezone_name: Some("UTC+01:00".to_owned()),
        });

        let decoded = WireValue::from_monty(&original)
            .into_monty()
            .expect("datetime should round-trip");
        assert_eq!(decoded, original);
    }

    #[test]
    fn wire_value_round_trips_naive_datetime() {
        let original = MontyObject::datetime(MontyDateTime {
            year: 2026,
            month: 1,
            day: 1,
            hour: 0,
            minute: 0,
            second: 0,
            microsecond: 0,
            offset_seconds: None,
            timezone_name: None,
        });

        let decoded = WireValue::from_monty(&original)
            .into_monty()
            .expect("naive datetime should round-trip");
        assert_eq!(decoded, original);
    }

    #[test]
    fn wire_value_round_trips_timedelta() {
        let original = MontyObject::timedelta(MontyTimeDelta {
            days: -1,
            seconds: 3600,
            microseconds: 500_000,
        });

        let decoded = WireValue::from_monty(&original)
            .into_monty()
            .expect("timedelta should round-trip");
        assert_eq!(decoded, original);
    }

    #[test]
    fn wire_value_round_trips_timezone() {
        let original = MontyObject::timezone(MontyTimeZone {
            offset_seconds: -18000,
            name: Some("EST".to_owned()),
        });

        let decoded = WireValue::from_monty(&original)
            .into_monty()
            .expect("timezone should round-trip");
        assert_eq!(decoded, original);
    }

    #[test]
    fn wire_value_round_trips_utc_timezone() {
        let original = MontyObject::timezone(MontyTimeZone {
            offset_seconds: 0,
            name: None,
        });

        let decoded = WireValue::from_monty(&original)
            .into_monty()
            .expect("utc timezone should round-trip");
        assert_eq!(decoded, original);
    }

    #[test]
    fn wire_value_preserves_latest_monty_boundary_variants() {
        let class = MontyObject::class_type("Widget", MontyUuid::from_u128(8), false, false, []);
        let class_wire = WireValue::from_monty(&class);
        assert_eq!(class_wire.nodes[0].kind, WIRE_VALUE_CLASS);
        assert_eq!(class_wire.nodes[0].name, "Widget");
        assert_eq!(class_wire.into_monty().unwrap(), class);

        let builtin = MontyObject::builtin_function(BuiltinsFunctions::Len);
        let builtin_wire = WireValue::from_monty(&builtin);
        assert_eq!(builtin_wire.nodes[0].kind, WIRE_VALUE_BUILTIN_FUNCTION);
        assert_eq!(builtin_wire.into_monty().unwrap(), builtin);

        let file = MontyObject::file_handle(MontyFileHandle {
            path: "/virtual/data.txt".to_owned(),
            mode: FileMode::Read(false),
            position: 17,
        });
        let file_wire = WireValue::from_monty(&file);
        assert_eq!(file_wire.nodes[0].kind, WIRE_VALUE_FILE_HANDLE);
        assert_eq!(file_wire.into_monty().unwrap(), file);

        let cycle = WireValue::from_monty(&MontyObject::cycle("[...]"));
        assert_eq!(cycle.nodes[0].kind, WIRE_VALUE_CYCLE);
        assert_eq!(cycle.nodes[0].string_value, "[...]");
        assert!(cycle.into_monty().is_err());
    }

    #[test]
    fn graph_wire_preserves_shared_children_and_checks_references() {
        let mut graph = unstable::MontyGraph::new();
        let mut root = graph.push(MontyNode::Int(42));
        for _ in 0..50 {
            root = graph.push(MontyNode::List(vec![root, root]));
        }
        let value = unstable::object_from_graph(graph, root).unwrap();
        let wire = WireValue::from_monty(&value);
        assert_eq!(wire.nodes.len(), 51);
        let encoded = rmp_serde::to_vec_named(&wire).unwrap();
        let mut decoded: WireValue = rmp_serde::from_slice(&encoded).unwrap();
        assert_eq!(
            unstable::graph_parts(&decoded.clone().into_monty().unwrap()),
            unstable::graph_parts(&value)
        );
        decoded.nodes[1].items[0] = NodeId(1);
        assert!(decoded.into_monty().is_err());
        let mut wire = WireValue::from_monty(&MontyObject::none());
        wire.root = NodeId(1);
        assert!(wire.into_monty().is_err());
    }

    #[test]
    fn wire_value_round_trips_protocol_nine_variants() {
        for original in [
            MontyObject::not_implemented(),
            MontyObject::complex(-0.0, 2.5),
            MontyObject::decimal("-0.0400"),
            MontyObject::bytes(vec![0, 127, 128, 255]),
            MontyObject::time(MontyTime {
                hour: 0,
                minute: 3,
                second: 20,
                microsecond: 1,
                offset_seconds: Some(0),
                timezone_name: Some("UTC".to_owned()),
                fold: 1,
            }),
            MontyObject::time(MontyTime {
                hour: 0,
                minute: 0,
                second: 0,
                microsecond: 0,
                offset_seconds: None,
                timezone_name: None,
                fold: 0,
            }),
            MontyObject::async_function("fetch", None),
            MontyObject::module(
                "plugin",
                MontyUuid::from_u128(9),
                [(MontyObject::string("n"), MontyObject::int(42))],
            ),
        ] {
            let encoded = rmp_serde::to_vec_named(&WireValue::from_monty(&original)).unwrap();
            let decoded: WireValue = rmp_serde::from_slice(&encoded).unwrap();
            assert_eq!(decoded.into_monty().unwrap(), original);
        }
    }
}
