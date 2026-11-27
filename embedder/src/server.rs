//! HTTP side of the sidecar: health, info and single-item debug endpoints (curl-friendly).
//! The Go services use the gRPC API (see grpc.rs).

use crate::engine::{EmbedError, Engine};
use axum::{
    extract::{DefaultBodyLimit, State},
    http::StatusCode,
    response::{IntoResponse, Response},
    routing::{get, post},
    Json, Router,
};
use serde::{Deserialize, Serialize};
use std::sync::Arc;

const MAX_TEXT_CHARS: usize = 10_000;

#[derive(Serialize)]
struct EmbeddingResponse {
    model: String,
    dim: usize,
    embedding: Vec<f32>,
}

#[derive(Deserialize)]
struct TextRequest {
    text: String,
}

enum ApiError {
    BadInput(String),
    Overloaded,
    Internal(String),
}

impl IntoResponse for ApiError {
    fn into_response(self) -> Response {
        let (status, msg) = match self {
            ApiError::BadInput(m) => (StatusCode::UNPROCESSABLE_ENTITY, m),
            ApiError::Overloaded => (StatusCode::SERVICE_UNAVAILABLE, "overloaded, retry later".to_string()),
            ApiError::Internal(m) => {
                tracing::error!(error = %m, "internal error");
                (StatusCode::INTERNAL_SERVER_ERROR, "internal error".to_string())
            }
        };
        (status, Json(serde_json::json!({ "error": msg }))).into_response()
    }
}

impl From<EmbedError> for ApiError {
    fn from(e: EmbedError) -> Self {
        match e {
            EmbedError::BadInput(m) => ApiError::BadInput(m),
            EmbedError::Overloaded => ApiError::Overloaded,
            EmbedError::Internal(e) => ApiError::Internal(format!("{e:#}")),
        }
    }
}

fn respond(engine: &Engine, embedding: Vec<f32>) -> Json<EmbeddingResponse> {
    Json(EmbeddingResponse {
        model: engine.info.model.clone(),
        dim: embedding.len(),
        embedding,
    })
}

async fn embed_image(State(engine): State<Arc<Engine>>, body: axum::body::Bytes) -> Result<Json<EmbeddingResponse>, ApiError> {
    if body.is_empty() {
        return Err(ApiError::BadInput("empty request body".into()));
    }
    let v = engine.embed_images(vec![body.to_vec()]).await.remove(0)?;
    Ok(respond(&engine, v))
}

async fn embed_text(State(engine): State<Arc<Engine>>, Json(req): Json<TextRequest>) -> Result<Json<EmbeddingResponse>, ApiError> {
    if req.text.chars().count() > MAX_TEXT_CHARS {
        return Err(ApiError::BadInput(format!("text longer than {MAX_TEXT_CHARS} characters")));
    }
    let v = engine.embed_texts(vec![req.text]).await.remove(0)?;
    Ok(respond(&engine, v))
}

async fn info(State(engine): State<Arc<Engine>>) -> Json<crate::engine::Info> {
    Json(engine.info.clone())
}

/// Batching effectiveness: items / batches is the average batch size.
async fn stats(State(engine): State<Arc<Engine>>) -> Json<serde_json::Value> {
    let tower = |(batches, items, max_batch): (u64, u64, u64)| serde_json::json!({ "batches": batches, "items": items, "max_batch": max_batch });
    Json(serde_json::json!({ "image": tower(engine.image_stats()), "text": tower(engine.text_stats()) }))
}

pub fn router(engine: Arc<Engine>, max_image_bytes: usize) -> Router {
    Router::new()
        .route("/healthz", get(|| async { "ok" }))
        .route("/info", get(info))
        .route("/stats", get(stats))
        .route("/embed/image", post(embed_image))
        .route("/embed/text", post(embed_text))
        .layer(DefaultBodyLimit::max(max_image_bytes))
        .with_state(engine)
}
