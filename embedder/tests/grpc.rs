//! gRPC API tests: a real tonic server on a loopback port, a generated client, the real ONNX Runtime
//! with tiny synthetic models. Skipped unless ORT_DYLIB_PATH is set.

use embedder::config::{Config, Device};
use embedder::engine::Engine;
use embedder::grpc;
use embedder::pb::{
    embedder_client::EmbedderClient, item_result::Outcome, EmbedImagesRequest, EmbedTextsRequest, InfoRequest,
    TranslateRequest,
};
use image::{ImageFormat, Rgb, RgbImage};
use std::io::Cursor;
use std::path::PathBuf;
use std::sync::Arc;
use tokio_stream::wrappers::TcpListenerStream;
use tonic::Code;

fn config() -> Config {
    let d = PathBuf::from(env!("CARGO_MANIFEST_DIR")).join("tests/fixtures");
    Config {
        listen_addr: "127.0.0.1:0".into(),
        grpc_addr: "127.0.0.1:0".into(),
        model_name: "tiny-grpc".into(),
        vision_model: d.join("vision_model.onnx"),
        text_model: d.join("text_model.onnx"),
        tokenizer: d.join("tokenizer.json"),
        image_size: 16,
        image_mean: [0.5; 3],
        image_std: [0.5; 3],
        text_max_len: 8,
        text_lowercase: true,
        pad_token_id: None,
        image_output: None,
        text_output: None,
        device: Device::Cpu,
        cuda_device_id: 0,
        intra_threads: 1,
        max_batch_size: 4,
        batch_max_wait_ms: 20,
        max_request_items: 5,
        max_request_bytes: 64 * 1024,
        translate_model_dir: None,
        german_threshold: 0.5,
        translate_threads: 1,
        doc_model_dir: None,
        doc_max_len: 512,
    }
}

fn png(color: [u8; 3]) -> Vec<u8> {
    let mut buf = Cursor::new(Vec::new());
    RgbImage::from_pixel(32, 24, Rgb(color)).write_to(&mut buf, ImageFormat::Png).unwrap();
    buf.into_inner()
}

fn norm(v: &[f32]) -> f32 {
    v.iter().map(|x| x * x).sum::<f32>().sqrt()
}

async fn serve(cfg: Config) -> EmbedderClient<tonic::transport::Channel> {
    let engine = Arc::new(Engine::load(cfg).expect("load"));
    let listener = tokio::net::TcpListener::bind("127.0.0.1:0").await.unwrap();
    let addr = listener.local_addr().unwrap();
    tokio::spawn(
        tonic::transport::Server::builder()
            .add_service(grpc::server(engine))
            .serve_with_incoming(TcpListenerStream::new(listener)),
    );
    EmbedderClient::connect(format!("http://{addr}")).await.expect("connect")
}

#[tokio::test(flavor = "multi_thread", worker_threads = 4)]
async fn grpc_api() {
    if std::env::var("ORT_DYLIB_PATH").is_err() {
        eprintln!("ORT_DYLIB_PATH not set; skipping");
        return;
    }
    let mut client = serve(config()).await;

    // GetInfo
    let info = client.get_info(InfoRequest {}).await.unwrap().into_inner();
    assert_eq!((info.model.as_str(), info.dim), ("tiny-grpc", 8));
    assert_eq!((info.max_image_batch, info.max_text_batch, info.max_request_items), (4, 4, 5));
    assert_eq!(info.image_size, 16);
    assert_eq!(info.translation_model, "");

    // Translate without a translation model.
    let e = client.translate(TranslateRequest { text: "Hund am Strand".into() }).await.unwrap_err();
    assert_eq!(e.code(), Code::Unimplemented, "{e}");

    // EmbedTexts: order kept, per-item error for the empty text, vectors normalized.
    let resp = client
        .embed_texts(EmbedTextsRequest { texts: vec!["ein hund".into(), "".into(), "a red car".into()] })
        .await
        .unwrap()
        .into_inner();
    assert_eq!((resp.model.as_str(), resp.dim, resp.results.len()), ("tiny-grpc", 8, 3));
    let vec_of = |i: usize| match resp.results[i].outcome.as_ref().unwrap() {
        Outcome::Embedding(e) => e.values.clone(),
        Outcome::InvalidInput(m) => panic!("item {i} unexpectedly invalid: {m}"),
    };
    assert!((norm(&vec_of(0)) - 1.0).abs() < 1e-4 && vec_of(0).len() == 8);
    assert!(matches!(resp.results[1].outcome, Some(Outcome::InvalidInput(_))));
    assert_ne!(vec_of(0), vec_of(2));

    // EmbedImages: a corrupt image is reported for its slot only.
    let resp = client
        .embed_images(EmbedImagesRequest { images: vec![png([255, 0, 0]), b"not an image".to_vec(), png([0, 0, 255])] })
        .await
        .unwrap()
        .into_inner();
    assert!(matches!(resp.results[0].outcome, Some(Outcome::Embedding(_))));
    match &resp.results[1].outcome {
        Some(Outcome::InvalidInput(m)) => {
            assert!(m.contains("decode") || m.contains("format"), "{m}")
        }
        other => panic!("slot 1: {other:?}"),
    }
    assert!(matches!(resp.results[2].outcome, Some(Outcome::Embedding(_))));

    // Request-level validation.
    let e = client.embed_texts(EmbedTextsRequest { texts: vec![] }).await.unwrap_err();
    assert_eq!(e.code(), Code::InvalidArgument);
    let e = client
        .embed_texts(EmbedTextsRequest { texts: (0..6).map(|i| format!("hund {i}")).collect() })
        .await
        .unwrap_err();
    assert_eq!(e.code(), Code::InvalidArgument, "{e}");
    assert!(e.message().contains("too many"));

    // Requests above max_request_bytes are rejected rather than buffered.
    let e = client.embed_images(EmbedImagesRequest { images: vec![vec![0u8; 100 * 1024]] }).await.unwrap_err();
    assert_ne!(e.code(), Code::Ok);

    // Concurrent clients are all served (and share ONNX calls).
    let mut tasks = Vec::new();
    for i in 0..12 {
        let mut c = client.clone();
        tasks.push(tokio::spawn(async move {
            c.embed_texts(EmbedTextsRequest { texts: vec![format!("katze {i}")] }).await.unwrap().into_inner()
        }));
    }
    for t in tasks {
        assert_eq!(t.await.unwrap().results.len(), 1);
    }
}

/// Also needs TRANSLATE_MODEL_DIR (e.g. models/opus-mt-de-en).
#[tokio::test(flavor = "multi_thread", worker_threads = 4)]
async fn grpc_translate() {
    let (Ok(_), Ok(dir)) = (std::env::var("ORT_DYLIB_PATH"), std::env::var("TRANSLATE_MODEL_DIR")) else {
        eprintln!("ORT_DYLIB_PATH or TRANSLATE_MODEL_DIR not set; skipping");
        return;
    };
    let mut cfg = config();
    cfg.translate_model_dir = Some(dir.into());
    let mut client = serve(cfg).await;
    assert_ne!(client.get_info(InfoRequest {}).await.unwrap().into_inner().translation_model, "");

    let r = client.translate(TranslateRequest { text: " Hund am Strand ".into() }).await.unwrap().into_inner();
    assert!(r.translated && r.text.contains("beach"), "{r:?}");
    let r = client.translate(TranslateRequest { text: "barn".into() }).await.unwrap().into_inner();
    assert!(!r.translated && r.text == "barn", "{r:?}");

    for text in ["  ".to_string(), "a".repeat(501)] {
        let e = client.translate(TranslateRequest { text }).await.unwrap_err();
        assert_eq!(e.code(), Code::InvalidArgument, "{e}");
    }
    // 500 characters are allowed (umlauts count as one).
    assert!(client.translate(TranslateRequest { text: "ä".repeat(500) }).await.is_ok());
}
