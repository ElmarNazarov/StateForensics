use std::io::{self, Read, Write};

fn main() {
    let mut input = Vec::new();
    if let Err(e) = io::stdin().read_to_end(&mut input) {
        eprintln!("{{\"error\":{{\"code\":\"INFRA_ERROR\",\"message\":\"stdin: {e}\"}}}}");
        std::process::exit(5);
    }
    let (out, code) = sf_engine::handle(&input);
    let stdout = io::stdout();
    let mut lock = stdout.lock();
    let _ = lock.write_all(out.as_bytes());
    let _ = lock.write_all(b"\n");
    std::process::exit(code);
}
