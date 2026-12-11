//! Integration tests against the real ONNX Runtime using tiny synthetic models
//! (see tests/fixtures/make_fixtures.py). Skipped unless ORT_DYLIB_PATH points to a
//! libonnxruntime shared library.

use embedder::config::{Config, Device};
use embedder::engine::{EmbedError, Engine};
use image::{ImageFormat, Rgb, RgbImage};
use std::io::Cursor;
use std::path::PathBuf;
use std::sync::Arc;

fn fixtures() -> PathBuf {
    PathBuf::from(env!("CARGO_MANIFEST_DIR")).join("tests/fixtures")
}

fn cfg(text_model: &str, max_len: usize) -> Config {
    let d = fixtures();
    Config {
        listen_addr: "127.0.0.1:0".into(),
        grpc_addr: "127.0.0.1:0".into(),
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
        max_batch_size: 8,
        // Generous window so concurrent test tasks reliably end up in one batch.
        batch_max_wait_ms: 100,
        max_request_items: 64,
        max_request_bytes: 1 << 20,
        translate_model_dir: None,
        german_threshold: 0.5,
        translate_threads: 1,
        doc_model_dir: None,
        doc_max_len: 512,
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

fn ok(r: Result<Vec<f32>, EmbedError>) -> Vec<f32> {
    match r {
        Ok(v) => v,
        Err(e) => panic!("expected Ok, got {e:?}"),
    }
}

// One test function: the ONNX Runtime environment is process-global, and this keeps the scenarios
// (which build several engines) strictly sequential.
#[tokio::test(flavor = "multi_thread", worker_threads = 4)]
async fn engine_end_to_end() {
    if !have_ort() {
        return;
    }

    let engine = Arc::new(Engine::load(cfg("text_model.onnx", 8)).expect("load"));
    assert_eq!(engine.info.dim, 8);
    assert_eq!(engine.info.model, "tiny-test");
    assert_eq!(engine.info.max_image_batch, 8, "dynamic-batch fixture must allow batching");
    assert_eq!(engine.info.max_text_batch, 8);

    // Unit-normalized and deterministic; the rank-3 decoy output must not be picked.
    let a = ok(engine.embed_texts(vec!["Ein Hund".into()]).await.remove(0));
    assert_eq!(a.len(), 8);
    assert!((norm(&a) - 1.0).abs() < 1e-4);
    assert_eq!(a, ok(engine.embed_texts(vec!["Ein Hund".into()]).await.remove(0)));
    // Lowercasing is applied.
    assert_eq!(a, ok(engine.embed_texts(vec!["ein hund".into()]).await.remove(0)));
    let b = ok(engine.embed_texts(vec!["eine katze".into()]).await.remove(0));
    assert!(cos(&a, &b) < 0.9999);

    let red = ok(engine.embed_images(vec![png([255, 0, 0])]).await.remove(0));
    let blue = ok(engine.embed_images(vec![png([0, 0, 255])]).await.remove(0));
    assert_eq!(red.len(), 8);
    assert!((norm(&red) - 1.0).abs() < 1e-4);
    assert!(cos(&red, &blue) < 0.9999);

    // ---- batching ----------------------------------------------------------------------------

    // A batch gives the same vectors as the items embedded one by one, in request order.
    let words = ["ein hund", "a red car", "katze am strand", "dog", "cat cat cat"];
    let batched = engine.embed_texts(words.iter().map(|s| s.to_string()).collect()).await;
    assert_eq!(batched.len(), words.len());
    for (w, r) in words.iter().zip(batched) {
        let single = ok(engine.embed_texts(vec![w.to_string()]).await.remove(0));
        let r = ok(r);
        assert!(cos(&single, &r) > 0.9999, "batched != single for {w:?}");
    }
    let imgs = engine.embed_images(vec![png([255, 0, 0]), png([0, 0, 255]), png([0, 255, 0])]).await;
    assert!(cos(&ok(imgs.into_iter().next().unwrap()), &red) > 0.9999);

    // One bad item must not fail the others, and keeps its position.
    let mixed = engine.embed_images(vec![png([255, 0, 0]), b"garbage".to_vec(), png([0, 0, 255])]).await;
    assert!(mixed[0].is_ok() && mixed[2].is_ok());
    assert!(matches!(mixed[1], Err(EmbedError::BadInput(_))));
    assert!(cos(mixed[2].as_ref().unwrap(), &blue) > 0.9999, "result order must follow the request");
    let texts = engine.embed_texts(vec!["hund".into(), "  ".into()]).await;
    assert!(texts[0].is_ok() && matches!(texts[1], Err(EmbedError::BadInput(_))));

    // Concurrent independent callers are coalesced into shared ONNX calls.
    let (batches_before, items_before, _) = engine.text_stats();
    let mut tasks = Vec::new();
    for i in 0..24 {
        let e = engine.clone();
        tasks.push(tokio::spawn(async move { e.embed_texts(vec![format!("hund {}", i % 5)]).await.remove(0) }));
    }
    for t in tasks {
        ok(t.await.unwrap());
    }
    let (batches_after, items_after, max_seen) = engine.text_stats();
    let (batches, items) = (batches_after - batches_before, items_after - items_before);
    assert_eq!(items, 24);
    assert!(batches < items, "24 concurrent requests ran in {batches} ONNX calls: no coalescing");
    assert!(max_seen > 1 && max_seen <= 8, "max batch seen {max_seen}, limit 8");

    // Caller errors.
    assert!(matches!(engine.embed_images(vec![vec![]]).await[0], Err(EmbedError::BadInput(_))));

    // ---- other model variants ----------------------------------------------------------------

    // A model with an attention_mask input: padding must not change the result (also in batches).
    let m6 = Engine::load(cfg("text_model_mask.onnx", 6)).expect("load masked 6");
    let m12 = Engine::load(cfg("text_model_mask.onnx", 12)).expect("load masked 12");
    let q = vec!["ein hund am strand".to_string(), "a red car".to_string()];
    let v6 = m6.embed_texts(q.clone()).await;
    let v12 = m12.embed_texts(q).await;
    for (x, y) in v6.into_iter().zip(v12) {
        for (p, r) in ok(x).iter().zip(ok(y).iter()) {
            assert!((p - r).abs() < 1e-5, "mask not honoured in batch");
        }
    }

    // An export with a static batch dimension of 1: batching must be switched off, not crash.
    let fixed = Engine::load(cfg("text_model_fixed.onnx", 8)).expect("fixed-batch model must still load");
    assert_eq!(fixed.info.max_text_batch, 1);
    assert_eq!(fixed.info.max_image_batch, 8, "the vision tower is unaffected");
    let r = fixed.embed_texts(vec!["hund".into(), "katze".into(), "dog".into()]).await;
    assert!(r.iter().all(|x| x.is_ok()), "items must still be processed one by one");
    assert!(fixed.text_stats().2 <= 1);

    // Batching can be disabled by configuration.
    let mut off = cfg("text_model.onnx", 8);
    off.max_batch_size = 1;
    let off = Engine::load(off).unwrap();
    assert_eq!((off.info.max_image_batch, off.info.max_text_batch), (1, 1));

    // Explicit output selection that doesn't exist fails with a helpful message.
    let mut bad = cfg("text_model.onnx", 8);
    bad.text_output = Some("does_not_exist".into());
    let err = Engine::load(bad).err().expect("must fail").to_string();
    assert!(err.contains("does_not_exist") && err.contains("pooler_output"), "{err}");

    // Selecting the rank-3 output explicitly must be rejected with an actionable error.
    let mut rank3 = cfg("text_model.onnx", 8);
    rank3.image_output = Some("last_hidden_state".into());
    let err = format!("{:#}", Engine::load(rank3).err().expect("must fail"));
    assert!(err.contains("expected [1, D]"), "{err}");
}
