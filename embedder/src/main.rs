use anyhow::Result;
use embedder::{config::Config, engine::Engine, server};
use std::sync::Arc;

#[tokio::main]
async fn main() -> Result<()> {
    tracing_subscriber::fmt()
        .with_env_filter(tracing_subscriber::EnvFilter::try_from_default_env().unwrap_or_else(|_| "info".into()))
        .init();

    let cfg = Config::from_env()?;
    let listen = cfg.listen_addr.clone();
    let max_image_bytes = cfg.max_image_bytes;
    tracing::info!(model = %cfg.model_name, device = ?cfg.device, "loading models");

    // Model loading and the probe inference are blocking and can take seconds.
    let engine = Arc::new(tokio::task::spawn_blocking(move || Engine::load(cfg)).await??);
    tracing::info!(dim = engine.info.dim, model = %engine.info.model, "models ready");

    let listener = tokio::net::TcpListener::bind(&listen).await?;
    tracing::info!(addr = %listen, "listening");
    axum::serve(listener, server::router(engine, max_image_bytes))
        .with_graceful_shutdown(async {
            let _ = tokio::signal::ctrl_c().await;
        })
        .await?;
    Ok(())
}
