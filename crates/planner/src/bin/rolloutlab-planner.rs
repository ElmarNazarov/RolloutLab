//! rolloutlab-planner: pure JSON-in/JSON-out engine. No network, no shell, no file writes.
//!
//! Usage:
//!   rolloutlab-planner plan [--graph] [--no-por] [--z3 <path>] < ir.json > plan-result.json
//!   rolloutlab-planner validate < ir.json
//!   rolloutlab-planner hash < ir.json
//!   rolloutlab-planner version
//! Exit codes: 0 ok, 2 invalid input, 5 internal error.

use rolloutlab_ir::{Ir, ir_digest, validate};
use rolloutlab_planner::{ENGINE_VERSION, Options, plan};
use rolloutlab_solver_protocol::ExternalSolver;
use std::io::{Read, Write};

/// Hard input cap: the control plane never sends more; larger input is rejected, not parsed.
const MAX_INPUT_BYTES: u64 = 16 * 1024 * 1024;

fn read_ir() -> Result<Ir, String> {
    let mut buf = String::new();
    std::io::stdin()
        .take(MAX_INPUT_BYTES + 1)
        .read_to_string(&mut buf)
        .map_err(|e| format!("read stdin: {e}"))?;
    if buf.len() as u64 > MAX_INPUT_BYTES {
        return Err("input exceeds 16 MiB cap".into());
    }
    serde_json::from_str(&buf).map_err(|e| format!("invalid IR JSON: {e}"))
}

fn emit(v: &impl serde::Serialize) -> i32 {
    let out = serde_json::to_string_pretty(v).expect("serialize");
    let mut so = std::io::stdout().lock();
    if so
        .write_all(out.as_bytes())
        .and_then(|_| so.write_all(b"\n"))
        .is_err()
    {
        return 5;
    }
    0
}

fn fail(code: i32, msg: &str) -> i32 {
    let _ = emit(
        &serde_json::json!({"error": {"code": if code == 2 {"INVALID_INPUT"} else {"INTERNAL_ERROR"}, "message": msg}}),
    );
    code
}

fn main() {
    let args: Vec<String> = std::env::args().skip(1).collect();
    let code = match args.first().map(String::as_str) {
        Some("version") => emit(
            &serde_json::json!({"engine": ENGINE_VERSION, "irVersion": rolloutlab_ir::IR_VERSION, "resultVersion": rolloutlab_planner::result::RESULT_VERSION}),
        ),
        Some("validate") => match read_ir() {
            Ok(ir) => {
                let errs = validate(&ir);
                let c = emit(
                    &serde_json::json!({"valid": errs.is_empty(), "errors": errs, "irDigest": ir_digest(&ir)}),
                );
                if errs.is_empty() { c } else { 2 }
            }
            Err(e) => fail(2, &e),
        },
        Some("hash") => match read_ir() {
            Ok(ir) => emit(&serde_json::json!({"irDigest": ir_digest(&ir)})),
            Err(e) => fail(2, &e),
        },
        Some("plan") => match read_ir() {
            Ok(ir) => {
                let mut opts = Options::default();
                let mut it = args.iter().skip(1);
                while let Some(a) = it.next() {
                    match a.as_str() {
                        "--graph" => opts.include_graph = true,
                        "--no-por" => opts.partial_order_reduction = false,
                        "--z3" => {
                            if let Some(p) = it.next() {
                                opts.external_solver = Some(ExternalSolver {
                                    binary: p.clone(),
                                    memory_mb: 512,
                                });
                            }
                        }
                        _ => {}
                    }
                }
                let r = plan(&ir, &opts);
                let invalid = r.verdict == rolloutlab_planner::result::ModelVerdict::InvalidInput;
                let c = emit(&r);
                if invalid { 2 } else { c }
            }
            Err(e) => fail(2, &e),
        },
        _ => {
            eprintln!("usage: rolloutlab-planner <plan|validate|hash|version>");
            2
        }
    };
    std::process::exit(code);
}
