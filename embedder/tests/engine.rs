//! Integration tests against the real ONNX Runtime using tiny synthetic models
//! (see tests/fixtures/make_fixtures.py). Skipped unless ORT_DYLIB_PATH points to a
//! libonnxruntime shared library.

use embedder::config::{Config, Device};
use embedder::engine::{EmbedError, Engine};
use image::{ImageFormat, Rgb, RgbImage};
use std::io::Cursor;
use std::path::PathBuf;

fn fixtures() -> PathBuf {
    PathBuf::from(env!("CARGO_MANIFEST_DIR")).join("tests/fixtures")
}

fn cfg(text_model: &str, max_len: usize) -> Config {
    let d = fixtures();
    Config {
        listen_addr: "127.0.0.1:0".into(),
        model_name: "tiny-test".into(),
        vision_model: d.join("vision_model.onnx"),
        text_model: d.join(text_model),
        tokenizer: d.join("tokenizer.json"),
        image_size: 16,
        image_mean: [0.5; 3],
        image_std: [0.5; 3],
        text_max_len: max_len,
        text_lowercase: true,
        pad_token_id: None,
        image_output: None,
        text_output: None,
        device: Device::Cpu,
        cuda_device_id: 0,
        intra_threads: 1,
        max_image_bytes: 1 << 20,
    }
}

fn have_ort() -> bool {
    if std::env::var("ORT_DYLIB_PATH").is_err() {
        eprintln!("ORT_DYLIB_PATH not set; skipping");
        return false;
    }
    true
}

fn png(color: [u8; 3]) -> Vec<u8> {
    let mut buf = Cursor::new(Vec::new());
    RgbImage::from_pixel(32, 24, Rgb(color)).write_to(&mut buf, ImageFormat::Png).unwrap();
    buf.into_inner()
}

fn norm(v: &[f32]) -> f32 {
    v.iter().map(|x| x * x).sum::<f32>().sqrt()
}

fn cos(a: &[f32], b: &[f32]) -> f32 {
    a.iter().zip(b).map(|(x, y)| x * y).sum()
}

// One test function: the ONNX Runtime environment is process-global, and this keeps the
// scenarios (which build several engines) strictly sequential.
#[test]
fn engine_end_to_end() {
    if !have_ort() {
        return;
    }

    let engine = Engine::load(cfg("text_model.onnx", 8)).expect("load");
    assert_eq!(engine.info.dim, 8);
    assert_eq!(engine.info.model, "tiny-test");

    // Unit-normalized and deterministic; the rank-3 decoy output must not be picked.
    let a = engine.embed_text("Ein Hund").unwrap();
    assert_eq!(a.len(), 8);
    assert!((norm(&a) - 1.0).abs() < 1e-4);
    assert_eq!(a, engine.embed_text("Ein Hund").unwrap());
    // Lowercasing is applied.
    assert_eq!(a, engine.embed_text("ein hund").unwrap());
    // Different text -> different vector.
    let b = engine.embed_text("eine katze").unwrap();
    assert!(cos(&a, &b) < 0.9999);

    let red = engine.embed_image(&png([255, 0, 0])).unwrap();
    let blue = engine.embed_image(&png([0, 0, 255])).unwrap();
    assert_eq!(red.len(), 8);
    assert!((norm(&red) - 1.0).abs() < 1e-4);
    assert!(cos(&red, &blue) < 0.9999);
    assert_eq!(red, engine.embed_image(&png([255, 0, 0])).unwrap());

    // Caller errors are reported as BadInput, not Internal.
    assert!(matches!(engine.embed_image(b"nope"), Err(EmbedError::BadInput(_))));
    assert!(matches!(engine.embed_text("   "), Err(EmbedError::BadInput(_))));

    // A model with an attention_mask input: padding must not change the result.
    let m6 = Engine::load(cfg("text_model_mask.onnx", 6)).expect("load masked 6");
    let m12 = Engine::load(cfg("text_model_mask.onnx", 12)).expect("load masked 12");
    let v6 = m6.embed_text("ein hund am strand").unwrap();
    let v12 = m12.embed_text("ein hund am strand").unwrap();
    for (x, y) in v6.iter().zip(&v12) {
        assert!((x - y).abs() < 1e-5, "mask not honoured: {v6:?} vs {v12:?}");
    }

    // Explicit output selection that doesn't exist fails with a helpful message.
    let mut bad = cfg("text_model.onnx", 8);
    bad.text_output = Some("does_not_exist".into());
    let err = Engine::load(bad).err().expect("must fail").to_string();
    assert!(err.contains("does_not_exist") && err.contains("pooler_output"), "{err}");

    // Selecting the rank-3 output explicitly must be rejected with an actionable error.
    let mut rank3 = cfg("text_model.onnx", 8);
    rank3.image_output = Some("last_hidden_state".into());
    let err = Engine::load(rank3).err().expect("must fail").to_string();
    assert!(err.contains("expected [1, D]"), "{err}");
}
