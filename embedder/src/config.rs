//! Configuration, read once from environment variables.

use anyhow::{bail, Context, Result};
use std::path::PathBuf;

#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub enum Device {
    Cpu,
    Cuda,
}

#[derive(Debug, Clone)]
pub struct Config {
    /// HTTP: health, info and statistics.
    pub listen_addr: String,
    /// gRPC: the API used by the Go services.
    pub grpc_addr: String,
    pub model_name: String,
    pub vision_model: PathBuf,
    pub text_model: PathBuf,
    pub tokenizer: PathBuf,
    /// Side length of the (square) model input in pixels.
    pub image_size: u32,
    pub image_mean: [f32; 3],
    pub image_std: [f32; 3],
    /// Fixed sequence length the text tower was trained with (SigLIP 2: 64).
    pub text_max_len: usize,
    /// SigLIP 2 was trained on lowercased text.
    pub text_lowercase: bool,
    pub pad_token_id: Option<u32>,
    /// Name of the model output to use as embedding. `None` = auto-detect.
    pub image_output: Option<String>,
    pub text_output: Option<String>,
    pub device: Device,
    pub cuda_device_id: i32,
    pub intra_threads: usize,
    /// Upper bound of items per ONNX Runtime call; concurrent requests are coalesced up to this size.
    /// 1 disables batching.
    pub max_batch_size: usize,
    /// How long the batcher waits for more items after the first one arrived (milliseconds).
    pub batch_max_wait_ms: u64,
    /// Limits for one gRPC request.
    pub max_request_items: usize,
    pub max_request_bytes: usize,
    /// Marian opus-mt-de-en ONNX export for German -> English query translation; `None` = translation off.
    pub translate_model_dir: Option<PathBuf>,
    /// Text is translated only if the language detector's German confidence is at least this (0..1).
    pub german_threshold: f64,
    /// ONNX Runtime threads of the translation model; 0 = ONNX Runtime default (all cores, slower than 2-4 for
    /// a single query).
    pub translate_threads: usize,
    /// Multilingual text model of the e-mail templates (a directory with model.onnx and tokenizer.json, an export
    /// with a `sentence_embedding` output such as BAAI/bge-m3); `None` = off.
    pub doc_model_dir: Option<PathBuf>,
    /// Longest document in tokens; the rest is cut off.
    pub doc_max_len: usize,
}

fn env_opt(key: &str) -> Option<String> {
    std::env::var(key).ok().filter(|v| !v.trim().is_empty())
}

fn env_or(key: &str, default: &str) -> String {
    env_opt(key).unwrap_or_else(|| default.to_string())
}

fn parse_env<T: std::str::FromStr>(key: &str, default: T) -> Result<T>
where
    T::Err: std::fmt::Display,
{
    match env_opt(key) {
        None => Ok(default),
        Some(v) => v.trim().parse::<T>().map_err(|e| anyhow::anyhow!("{key}={v:?}: {e}")),
    }
}

fn parse_triple(key: &str, default: [f32; 3]) -> Result<[f32; 3]> {
    let Some(v) = env_opt(key) else {
        return Ok(default);
    };
    let parts: Vec<f32> = v
        .split(',')
        .map(|p| p.trim().parse::<f32>())
        .collect::<std::result::Result<_, _>>()
        .with_context(|| format!("{key}={v:?} must be three comma-separated floats"))?;
    match parts.as_slice() {
        [a, b, c] => Ok([*a, *b, *c]),
        _ => bail!("{key}={v:?} must contain exactly three values"),
    }
}

impl Config {
    pub fn from_env() -> Result<Self> {
        let model_dir = PathBuf::from(env_or("MODEL_DIR", "/models"));
        let device = match env_or("DEVICE", "cpu").to_lowercase().as_str() {
            "cpu" => Device::Cpu,
            "cuda" => Device::Cuda,
            other => bail!("DEVICE={other:?}: expected \"cpu\" or \"cuda\""),
        };
        let image_size: u32 = parse_env("IMAGE_SIZE", 224)?;
        if image_size == 0 {
            bail!("IMAGE_SIZE must be > 0");
        }
        let max_batch_size: usize = parse_env("MAX_BATCH_SIZE", 16)?;
        if max_batch_size == 0 {
            bail!("MAX_BATCH_SIZE must be >= 1 (1 disables batching)");
        }
        let text_max_len: usize = parse_env("TEXT_MAX_LEN", 64)?;
        if text_max_len == 0 {
            bail!("TEXT_MAX_LEN must be > 0");
        }
        Ok(Self {
            listen_addr: env_or("LISTEN_ADDR", "0.0.0.0:8081"),
            grpc_addr: env_or("GRPC_ADDR", "0.0.0.0:8082"),
            model_name: env_or("MODEL_NAME", "siglip2-base-patch16-224"),
            vision_model: model_dir.join(env_or("VISION_MODEL_FILE", "vision_model.onnx")),
            text_model: model_dir.join(env_or("TEXT_MODEL_FILE", "text_model.onnx")),
            tokenizer: model_dir.join(env_or("TOKENIZER_FILE", "tokenizer.json")),
            image_size,
            image_mean: parse_triple("IMAGE_MEAN", [0.5, 0.5, 0.5])?,
            image_std: parse_triple("IMAGE_STD", [0.5, 0.5, 0.5])?,
            text_max_len,
            text_lowercase: parse_env("TEXT_LOWERCASE", true)?,
            pad_token_id: env_opt("PAD_TOKEN_ID")
                .map(|v| v.trim().parse::<u32>())
                .transpose()
                .context("PAD_TOKEN_ID")?,
            image_output: env_opt("IMAGE_OUTPUT"),
            text_output: env_opt("TEXT_OUTPUT"),
            device,
            cuda_device_id: parse_env("CUDA_DEVICE_ID", 0)?,
            intra_threads: parse_env("INTRA_THREADS", 0)?,
            max_batch_size,
            batch_max_wait_ms: parse_env("BATCH_MAX_WAIT_MS", 5)?,
            max_request_items: parse_env("MAX_REQUEST_ITEMS", 64)?,
            max_request_bytes: parse_env("MAX_REQUEST_BYTES", 128 * 1024 * 1024)?,
            translate_model_dir: env_opt("TRANSLATE_MODEL_DIR").map(|d| model_dir.join(d)),
            german_threshold: parse_env("GERMAN_THRESHOLD", 0.5)?,
            translate_threads: parse_env("TRANSLATE_THREADS", 2)?,
            doc_model_dir: env_opt("DOC_MODEL_DIR").map(|d| model_dir.join(d)),
            doc_max_len: parse_env("DOC_MAX_LEN", 512)?,
        })
    }
}
