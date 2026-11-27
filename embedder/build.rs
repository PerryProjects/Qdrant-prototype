fn main() -> Result<(), Box<dyn std::error::Error>> {
    let proto = "../proto/embedder/v1/embedder.proto";
    println!("cargo:rerun-if-changed={proto}");
    // SAFETY: build scripts are single-threaded at this point.
    unsafe { std::env::set_var("PROTOC", protoc_bin_vendored::protoc_bin_path()?) };
    tonic_prost_build::configure().compile_protos(&[proto], &["../proto"])?;
    Ok(())
}
