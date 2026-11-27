//! HTTP API of the sidecar.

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
    Internal(String),
}

impl IntoResponse for ApiError {
    fn into_response(self) -> Response {
        let (status, msg) = match self {
            ApiError::BadInput(m) => (StatusCode::UNPROCESSABLE_ENTITY, m),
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
    let e = engine.clone();
    let v = tokio::task::spawn_blocking(move || e.embed_image(&body))
        .await
        .map_err(|e| ApiError::Internal(e.to_string()))??;
    Ok(respond(&engine, v))
}

async fn embed_text(State(engine): State<Arc<Engine>>, Json(req): Json<TextRequest>) -> Result<Json<EmbeddingResponse>, ApiError> {
    if req.text.chars().count() > MAX_TEXT_CHARS {
        return Err(ApiError::BadInput(format!("text longer than {MAX_TEXT_CHARS} characters")));
    }
    let e = engine.clone();
    let v = tokio::task::spawn_blocking(move || e.embed_text(&req.text))
        .await
        .map_err(|e| ApiError::Internal(e.to_string()))??;
    Ok(respond(&engine, v))
}

async fn info(State(engine): State<Arc<Engine>>) -> Json<crate::engine::Info> {
    Json(engine.info.clone())
}

pub fn router(engine: Arc<Engine>, max_image_bytes: usize) -> Router {
    Router::new()
        .route("/healthz", get(|| async { "ok" }))
        .route("/info", get(info))
        .route("/embed/image", post(embed_image))
        .route("/embed/text", post(embed_text))
        .layer(DefaultBodyLimit::max(max_image_bytes))
        .with_state(engine)
}
