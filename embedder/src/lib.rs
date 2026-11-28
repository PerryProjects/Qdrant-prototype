pub mod config;
pub mod engine;
pub mod grpc;
pub mod image_prep;
pub mod server;
pub mod text_prep;
pub mod translate;

/// Generated from proto/embedder/v1/embedder.proto.
pub mod pb {
    tonic::include_proto!("embedder.v1");
}
