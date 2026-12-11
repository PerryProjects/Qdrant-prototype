//! Document model tests against the real bge-m3 export. Skipped unless ORT_DYLIB_PATH and DOC_MODEL_DIR (the
//! directory scripts/download-model.sh fills, e.g. models/bge-m3) are set.

use embedder::config::Config;
use embedder::engine::Engine;

fn cos(a: &[f32], b: &[f32]) -> f32 {
    a.iter().zip(b).map(|(x, y)| x * y).sum()
}

#[tokio::test(flavor = "multi_thread", worker_threads = 2)]
async fn german_and_english_queries_meet_the_same_document() {
    let (Ok(_), Ok(dir)) = (std::env::var("ORT_DYLIB_PATH"), std::env::var("DOC_MODEL_DIR")) else {
        eprintln!("ORT_DYLIB_PATH or DOC_MODEL_DIR not set; skipping");
        return;
    };
    let models = std::path::PathBuf::from(env!("CARGO_MANIFEST_DIR")).join("../models");
    // SAFETY: set before the engine reads its configuration; no other thread reads the environment yet.
    unsafe {
        std::env::set_var("MODEL_DIR", &models);
        std::env::set_var("DOC_MODEL_DIR", std::path::Path::new(&dir).canonicalize().unwrap());
    }
    let cfg = Config::from_env().unwrap();
    let engine = tokio::task::spawn_blocking(move || Engine::load(cfg)).await.unwrap().unwrap();
    assert_eq!(engine.info.doc_dim, 1024);
    let texts = [
        "Black Friday: 40% off everything, this weekend only",
        "Black-Friday-Angebot",
        "black friday sale",
        "Reset your password",
    ];
    let v: Vec<Vec<f32>> = engine
        .embed_documents(texts.iter().map(|t| t.to_string()).collect())
        .await
        .unwrap()
        .into_iter()
        .map(|r| r.unwrap())
        .collect();
    let (de, en, other) = (cos(&v[1], &v[0]), cos(&v[2], &v[0]), cos(&v[3], &v[0]));
    assert!(de > other + 0.1 && en > other + 0.1, "de {de} en {en} unrelated {other}");
    // A batch of texts of different lengths gives the vectors of single calls.
    let single = engine.embed_documents(vec![texts[1].to_string()]).await.unwrap().remove(0).unwrap();
    assert!(cos(&single, &v[1]) > 0.999);
}
