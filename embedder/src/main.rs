use anyhow::Result;
use embedder::{config::Config, engine::Engine, grpc, server};
use std::sync::Arc;
use tokio::sync::watch;

#[tokio::main]
async fn main() -> Result<()> {
    tracing_subscriber::fmt()
        .with_env_filter(tracing_subscriber::EnvFilter::try_from_default_env().unwrap_or_else(|_| "info".into()))
        .init();

    let cfg = Config::from_env()?;
    let (http_addr, grpc_addr, max_image_bytes) = (cfg.listen_addr.clone(), cfg.grpc_addr.parse()?, cfg.max_image_bytes);
    tracing::info!(model = %cfg.model_name, device = ?cfg.device, "loading models");

    // Model loading and the probe inference are blocking and can take seconds.
    let engine = Arc::new(tokio::task::spawn_blocking(move || Engine::load(cfg)).await??);
    tracing::info!(
        dim = engine.info.dim,
        model = %engine.info.model,
        image_batch = engine.info.max_image_batch,
        text_batch = engine.info.max_text_batch,
        "models ready"
    );

    let (stop_tx, stop_rx) = watch::channel(false);
    tokio::spawn(async move {
        let _ = tokio::signal::ctrl_c().await;
        let _ = stop_tx.send(true);
    });
    let wait = |mut rx: watch::Receiver<bool>| async move {
        let _ = rx.wait_for(|stop| *stop).await;
    };

    let listener = tokio::net::TcpListener::bind(&http_addr).await?;
    tracing::info!(http = %http_addr, grpc = %grpc_addr, "listening");
    let http = axum::serve(listener, server::router(engine.clone(), max_image_bytes)).with_graceful_shutdown(wait(stop_rx.clone()));
    let grpc = tonic::transport::Server::builder()
        .add_service(grpc::server(engine))
        .serve_with_shutdown(grpc_addr, wait(stop_rx));

    let (h, g) = tokio::join!(http, grpc);
    h?;
    g?;
    Ok(())
}
