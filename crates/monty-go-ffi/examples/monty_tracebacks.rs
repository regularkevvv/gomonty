//! Generate reference tracebacks with the pinned, unmodified Monty interpreter.
//! Only run the reviewed upstream fixtures in this in-process test utility.
use std::{env, fs, io, path::Path};

use monty::{MontyRun, RunProgress};
use monty_types::{
    CompileOptions, ExtFunctionResult, MontyException, NameLookupResult, PrintWriter,
    ResourceLimits, ResourceTracker,
};
use serde::Serialize;

#[derive(Serialize)]
struct Fixture {
    name: String,
    source: String,
    traceback: String,
}

fn execute(name: &str, source: &str, external: &mut bool) -> Result<(), MontyException> {
    let program = MontyRun::new(source.to_owned(), name, vec![], CompileOptions::default())?;
    let limits = ResourceLimits::default()
        .max_recursion_depth(50)
        .max_memory(256 << 20)
        .max_feed_duration(std::time::Duration::from_secs(5));
    let mut event = program.start(vec![], ResourceTracker::new(limits), PrintWriter::Disabled)?;
    loop {
        event = match event {
            RunProgress::Complete(_) => return Ok(()),
            RunProgress::NameLookup(lookup) => {
                lookup.resume(NameLookupResult::Undefined, PrintWriter::Disabled)?
            }
            RunProgress::FunctionCall(call) => {
                *external = true;
                let result = ExtFunctionResult::NotFound(call.function_name.clone());
                call.resume(result, PrintWriter::Disabled)?
            }
            RunProgress::OsCall(call) => {
                call.resume_with(PrintWriter::Disabled, |op| op.no_handler_result())?
            }
            RunProgress::ResolveFutures(_) => panic!("{name} requires a future provider"),
        };
    }
}

fn main() -> Result<(), Box<dyn std::error::Error>> {
    let directory = env::args_os()
        .nth(1)
        .expect("pass the pinned monty/test_cases directory");
    let mut cases = Vec::new();
    let mut callbacks = 0;
    for entry in fs::read_dir(Path::new(&directory))? {
        let path = entry?.path();
        if path.extension().is_none_or(|ext| ext != "py") {
            continue;
        }
        let data = fs::read_to_string(&path)?.replace("\r\n", "\n");
        let Some((source, tail)) = data.split_once("\"\"\"\nTRACEBACK:\n") else {
            continue;
        };
        // Host and mounted filesystem cases require the upstream datatest harness.
        if let Some((header, _)) = source.split_once("# ///\n")
            && (header.contains("# call-external = true") || header.contains("# mount-fs = true"))
        {
            continue;
        }
        let source = source.trim_end().to_owned();
        let name = path.file_name().unwrap().to_str().unwrap().to_owned();
        let (expected, _) = tail.split_once("\n\"\"\"").expect("truncated fixture");
        let mut external = false;
        let traceback = execute(&name, &source, &mut external)
            .expect_err(&name)
            .to_string();
        // MontyRun::run rewinds a missing function to its name, but the
        // resumable API underlines the call. Use the unmodified result of
        // start/resume for that case. All other fixtures must agree verbatim.
        if external {
            callbacks += 1;
            assert_eq!(traceback.lines().last(), expected.lines().last(), "{name}");
        } else {
            assert_eq!(traceback, expected, "{name}");
        }
        cases.push(Fixture {
            name,
            source,
            traceback,
        });
    }
    assert!(!cases.is_empty(), "review the upstream fixture format");
    cases.sort_by(|a, b| a.name.cmp(&b.name));
    eprintln!(
        "{} upstream tracebacks, including {callbacks} missing callbacks",
        cases.len()
    );
    serde_json::to_writer(io::stdout().lock(), &cases)?;
    Ok(())
}
