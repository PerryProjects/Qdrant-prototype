//! gRPC service (the API used by the Go services).

use crate::engine::{EmbedError, Engine};
use crate::pb::{
    embedder_server::{Embedder, EmbedderServer},
    item_result::Outcome,
    EmbedImagesRequest, EmbedResponse, EmbedTextsRequest, Embedding, InfoRequest, InfoResponse, ItemResult,
    TranslateRequest, TranslateResponse,
};
use crate::translate::MAX_CHARS;
use std::sync::Arc;
use tonic::{Request, Response, Status};

pub struct Service {
    engine: Arc<Engine>,
}

pub fn server(engine: Arc<Engine>) -> EmbedderServer<Service> {
    let max = engine.info.max_request_bytes;
    // Responses stay small (batch * dim floats); the limit that matters is the request size.
    EmbedderServer::new(Service { engine }).max_decoding_message_size(max)
}

impl Service {
    /// Converts per-item results. Caller errors become per-item `invalid_input`; any infrastructure
    /// error fails the whole call so the client can retry it as a unit.
    fn respond(&self, results: Vec<Result<Vec<f32>, EmbedError>>) -> Result<Response<EmbedResponse>, Status> {
        let i = &self.engine.info;
        self.respond_as(&i.model, i.dim, results)
    }

    fn respond_as(
        &self,
        model: &str,
        dim: usize,
        results: Vec<Result<Vec<f32>, EmbedError>>,
    ) -> Result<Response<EmbedResponse>, Status> {
        let mut items = Vec::with_capacity(results.len());
        for r in results {
            let outcome = match r {
                Ok(values) => Outcome::Embedding(Embedding { values }),
                Err(EmbedError::BadInput(msg)) => Outcome::InvalidInput(msg),
                Err(EmbedError::Overloaded) => {
                    return Err(Status::resource_exhausted("inference queue is full, retry later"));
                }
                Err(EmbedError::Internal(e)) => {
                    tracing::error!(error = %format!("{e:#}"), "embedding failed");
                    return Err(Status::internal("embedding failed"));
                }
            };
            items.push(ItemResult { outcome: Some(outcome) });
        }
        Ok(Response::new(EmbedResponse { model: model.to_string(), dim: dim as u32, results: items }))
    }

    fn check_count(&self, n: usize) -> Result<(), Status> {
        let max = self.engine.info.max_request_items;
        if n == 0 {
            return Err(Status::invalid_argument("empty batch"));
        }
        if n > max {
            return Err(Status::invalid_argument(format!("too many items: {n} > {max}")));
        }
        Ok(())
    }
}

#[tonic::async_trait]
impl Embedder for Service {
    async fn get_info(&self, _: Request<InfoRequest>) -> Result<Response<InfoResponse>, Status> {
        let i = &self.engine.info;
        Ok(Response::new(InfoResponse {
            model: i.model.clone(),
            dim: i.dim as u32,
            device: i.device.to_string(),
            image_size: i.image_size,
            text_max_len: i.text_max_len as u32,
            max_image_batch: i.max_image_batch as u32,
            max_text_batch: i.max_text_batch as u32,
            max_request_items: i.max_request_items as u32,
            max_request_bytes: i.max_request_bytes as u64,
            translation_model: i.translation_model.clone(),
            doc_model: i.doc_model.clone(),
            doc_dim: i.doc_dim as u32,
        }))
    }

    async fn embed_images(&self, req: Request<EmbedImagesRequest>) -> Result<Response<EmbedResponse>, Status> {
        let images = req.into_inner().images;
        self.check_count(images.len())?;
        let results = self.engine.embed_images(images).await;
        self.respond(results)
    }

    async fn embed_texts(&self, req: Request<EmbedTextsRequest>) -> Result<Response<EmbedResponse>, Status> {
        let texts = req.into_inner().texts;
        self.check_count(texts.len())?;
        let results = self.engine.embed_texts(texts).await;
        self.respond(results)
    }

    async fn embed_documents(&self, req: Request<EmbedTextsRequest>) -> Result<Response<EmbedResponse>, Status> {
        let texts = req.into_inner().texts;
        self.check_count(texts.len())?;
        let results = self
            .engine
            .embed_documents(texts)
            .await
            .ok_or_else(|| Status::unimplemented("this sidecar has no document model"))?;
        let i = &self.engine.info;
        self.respond_as(&i.doc_model, i.doc_dim, results)
    }

    async fn translate(&self, req: Request<TranslateRequest>) -> Result<Response<TranslateResponse>, Status> {
        let translator =
            self.engine.translator().ok_or_else(|| Status::unimplemented("this sidecar has no translation model"))?;
        let text = req.into_inner().text.trim().to_string();
        let chars = text.chars().count();
        if chars == 0 || chars > MAX_CHARS {
            return Err(Status::invalid_argument(format!("text must have 1 to {MAX_CHARS} characters")));
        }
        match translator.translate(text.clone()).await {
            Ok(Some(english)) => Ok(Response::new(TranslateResponse { text: english, translated: true })),
            Ok(None) => Ok(Response::new(TranslateResponse { text, translated: false })),
            Err(EmbedError::Overloaded) => Err(Status::resource_exhausted("translation queue is full, retry later")),
            Err(e) => {
                tracing::error!(error = ?e, "translation failed");
                Err(Status::internal("translation failed"))
            }
        }
    }
}
