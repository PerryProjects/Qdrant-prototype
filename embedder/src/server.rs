//! HTTP side of the sidecar: health, info and batching statistics. The embedding API itself is gRPC
//! (see grpc.rs).

use crate::engine::Engine;
use axum::{extract::State, routing::get, Json, Router};
use std::sync::Arc;

async fn info(State(engine): State<Arc<Engine>>) -> Json<crate::engine::Info> {
    Json(engine.info.clone())
}

/// Batching effectiveness: items / batches is the average batch size.
async fn stats(State(engine): State<Arc<Engine>>) -> Json<serde_json::Value> {
    let tower = |(batches, items, max_batch): (u64, u64, u64)| serde_json::json!({ "batches": batches, "items": items, "max_batch": max_batch });
    Json(serde_json::json!({ "image": tower(engine.image_stats()), "text": tower(engine.text_stats()) }))
}

pub fn router(engine: Arc<Engine>) -> Router {
    Router::new()
        .route("/healthz", get(|| async { "ok" }))
        .route("/info", get(info))
        .route("/stats", get(stats))
        .with_state(engine)
}
