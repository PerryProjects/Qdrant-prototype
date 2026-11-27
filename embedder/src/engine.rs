//! ONNX Runtime wrapper: one session per tower (vision, text), L2-normalized outputs.

use crate::config::{Config, Device};
use crate::{image_prep, text_prep::TextEncoder};
use anyhow::{anyhow, bail, Context, Result};
use ort::{
    ep,
    session::{builder::GraphOptimizationLevel, Session},
    value::Tensor,
};
use std::sync::{Mutex, OnceLock};

/// Output names tried (in this order) when none is configured explicitly.
const PREFERRED_OUTPUTS: [&str; 3] = ["image_embeds", "text_embeds", "pooler_output"];

#[derive(Debug, Clone, serde::Serialize)]
pub struct Info {
    pub model: String,
    pub dim: usize,
    pub device: &'static str,
    pub image_size: u32,
    pub text_max_len: usize,
}

/// Errors caused by the caller's input (-> HTTP 422) as opposed to internal failures.
#[derive(Debug)]
pub enum EmbedError {
    BadInput(String),
    Internal(anyhow::Error),
}

impl From<anyhow::Error> for EmbedError {
    fn from(e: anyhow::Error) -> Self {
        EmbedError::Internal(e)
    }
}

struct Tower {
    session: Session,
    output: String,
}

pub struct Engine {
    cfg: Config,
    vision: Mutex<Tower>,
    text: Mutex<Tower>,
    text_feeds_mask: bool,
    encoder: TextEncoder,
    pub info: Info,
}

fn ort_err<E: std::fmt::Display>(ctx: &'static str) -> impl FnOnce(E) -> anyhow::Error {
    move |e| anyhow!("{ctx}: {e}")
}

fn pick_output(session: &Session, wanted: &Option<String>, what: &str) -> Result<String> {
    let names: Vec<&str> = session.outputs().iter().map(|o| o.name()).collect();
    if let Some(w) = wanted {
        if names.contains(&w.as_str()) {
            return Ok(w.clone());
        }
        bail!("{what}: configured output {w:?} not found; model outputs are {names:?}");
    }
    for p in PREFERRED_OUTPUTS {
        if names.contains(&p) {
            return Ok(p.to_string());
        }
    }
    names
        .first()
        .map(|s| s.to_string())
        .ok_or_else(|| anyhow!("{what}: model has no outputs"))
}

static ENV: OnceLock<ort::environment::Environment> = OnceLock::new();

/// ONNX Runtime allows exactly one environment per process, so it is created once and
/// shared. The execution providers of the first call win.
fn environment(cfg: &Config) -> Result<&'static ort::environment::Environment> {
    if let Some(env) = ENV.get() {
        return Ok(env);
    }
    let mut builder = ort::init().with_name("embedder");
    if cfg.device == Device::Cuda {
        // error_on_failure: do not silently fall back to CPU when a GPU was requested.
        builder = builder.with_execution_providers([cuda_ep(cfg.cuda_device_id)?]);
    }
    let env = builder
        .build()
        .map_err(|e| anyhow!("initializing ONNX Runtime (is ORT_DYLIB_PATH set to libonnxruntime?): {e}"))?;
    Ok(ENV.get_or_init(|| env))
}

fn load_session(env: &ort::environment::Environment, path: &std::path::Path, threads: usize) -> Result<Session> {
    let mut builder = Session::builder(env)
        .map_err(ort_err("creating session builder"))?
        .with_optimization_level(GraphOptimizationLevel::Level3)
        .map_err(ort_err("setting optimization level"))?;
    if threads > 0 {
        builder = builder.with_intra_threads(threads).map_err(ort_err("setting threads"))?;
    }
    builder
        .commit_from_file(path)
        .map_err(|e| anyhow!("loading model {}: {e}", path.display()))
}

fn l2_normalize(mut v: Vec<f32>) -> Result<Vec<f32>> {
    let norm = v.iter().map(|x| x * x).sum::<f32>().sqrt();
    if !norm.is_finite() || norm == 0.0 {
        bail!("embedding has zero or non-finite norm");
    }
    v.iter_mut().for_each(|x| *x /= norm);
    Ok(v)
}

/// Extracts a `[1, D]` (or `[D]`) float output as a flat vector.
fn extract_vector(outputs: &ort::session::SessionOutputs<'_>, name: &str) -> Result<Vec<f32>> {
    let value = outputs
        .get(name)
        .ok_or_else(|| anyhow!("output {name:?} missing from inference result"))?;
    let (shape, data) = value
        .try_extract_tensor::<f32>()
        .map_err(ort_err("reading output tensor"))?;
    let dims: Vec<i64> = shape.iter().copied().collect();
    let ok = match dims.as_slice() {
        [d] => *d > 0,
        [1, d] => *d > 0,
        _ => false,
    };
    if !ok {
        bail!("output {name:?} has shape {dims:?}; expected [1, D]. Set IMAGE_OUTPUT/TEXT_OUTPUT to the pooled embedding output");
    }
    Ok(data.to_vec())
}

impl Engine {
    pub fn load(cfg: Config) -> Result<Self> {
        let env = environment(&cfg)?;

        let vision_session = load_session(env, &cfg.vision_model, cfg.intra_threads)?;
        let text_session = load_session(env, &cfg.text_model, cfg.intra_threads)?;
        let text_inputs: Vec<String> = text_session.inputs().iter().map(|i| i.name().to_string()).collect();
        if !text_inputs.iter().any(|n| n == "input_ids") {
            bail!("text model must have an `input_ids` input; found {text_inputs:?}");
        }
        let text_feeds_mask = text_inputs.iter().any(|n| n == "attention_mask");
        if let Some(extra) = text_inputs.iter().find(|n| *n != "input_ids" && *n != "attention_mask") {
            bail!("text model has unsupported input {extra:?} (supported: input_ids, attention_mask)");
        }
        let vision_inputs: Vec<&str> = vision_session.inputs().iter().map(|i| i.name()).collect();
        if vision_inputs != ["pixel_values"] {
            bail!("vision model must have exactly one input `pixel_values`; found {vision_inputs:?}");
        }

        let vision = Tower {
            output: pick_output(&vision_session, &cfg.image_output, "vision model")?,
            session: vision_session,
        };
        let text = Tower {
            output: pick_output(&text_session, &cfg.text_output, "text model")?,
            session: text_session,
        };
        let encoder = TextEncoder::from_file(&cfg.tokenizer, cfg.text_max_len, cfg.text_lowercase, cfg.pad_token_id)?;

        let mut engine = Engine {
            vision: Mutex::new(vision),
            text: Mutex::new(text),
            text_feeds_mask,
            encoder,
            info: Info {
                model: cfg.model_name.clone(),
                dim: 0,
                device: if cfg.device == Device::Cuda { "cuda" } else { "cpu" },
                image_size: cfg.image_size,
                text_max_len: cfg.text_max_len,
            },
            cfg,
        };

        // Probe both towers once: determines the embedding size and fails fast if the
        // towers do not agree (e.g. mismatched exports).
        // A deterministic non-constant pattern in [-1, 1] (an all-zero tensor can yield a
        // degenerate zero vector with some models).
        let probe_pixels: Vec<f32> = (0..3 * (engine.cfg.image_size as usize).pow(2))
            .map(|i| (i as f32 * 0.37).sin())
            .collect();
        let probe_img = engine.run_vision(&probe_pixels)?;
        let probe_txt = engine.run_text("probe")?;
        if probe_img.len() != probe_txt.len() {
            bail!(
                "vision tower produces {} dims but text tower {}; they must come from the same model",
                probe_img.len(),
                probe_txt.len()
            );
        }
        engine.info.dim = probe_img.len();
        Ok(engine)
    }

    fn run_vision(&self, pixels: &[f32]) -> Result<Vec<f32>> {
        let s = self.cfg.image_size as i64;
        let tensor = Tensor::from_array(([1i64, 3, s, s], pixels.to_vec().into_boxed_slice()))
            .map_err(ort_err("building pixel tensor"))?;
        let mut tower = self.vision.lock().map_err(|_| anyhow!("vision session lock poisoned"))?;
        let name = tower.output.clone();
        let outputs = tower
            .session
            .run(ort::inputs!["pixel_values" => tensor])
            .map_err(ort_err("vision inference"))?;
        l2_normalize(extract_vector(&outputs, &name)?)
    }

    fn run_text(&self, text: &str) -> Result<Vec<f32>> {
        let enc = self.encoder.encode(text)?;
        let n = enc.input_ids.len() as i64;
        let ids = Tensor::from_array(([1i64, n], enc.input_ids.into_boxed_slice()))
            .map_err(ort_err("building input_ids tensor"))?;
        let mut tower = self.text.lock().map_err(|_| anyhow!("text session lock poisoned"))?;
        let name = tower.output.clone();
        let outputs = if self.text_feeds_mask {
            let mask = Tensor::from_array(([1i64, n], enc.attention_mask.into_boxed_slice()))
                .map_err(ort_err("building attention_mask tensor"))?;
            tower
                .session
                .run(ort::inputs!["input_ids" => ids, "attention_mask" => mask])
                .map_err(ort_err("text inference"))?
        } else {
            tower
                .session
                .run(ort::inputs!["input_ids" => ids])
                .map_err(ort_err("text inference"))?
        };
        l2_normalize(extract_vector(&outputs, &name)?)
    }

    /// Blocking; call from `spawn_blocking`.
    pub fn embed_image(&self, bytes: &[u8]) -> std::result::Result<Vec<f32>, EmbedError> {
        let pixels = image_prep::preprocess(bytes, self.cfg.image_size, self.cfg.image_mean, self.cfg.image_std)
            .map_err(|e| EmbedError::BadInput(e.to_string()))?;
        Ok(self.run_vision(&pixels).context("embedding image")?)
    }

    /// Blocking; call from `spawn_blocking`.
    pub fn embed_text(&self, text: &str) -> std::result::Result<Vec<f32>, EmbedError> {
        if text.trim().is_empty() {
            return Err(EmbedError::BadInput("text must not be empty".into()));
        }
        Ok(self.run_text(text).context("embedding text")?)
    }
}

#[cfg(feature = "cuda")]
fn cuda_ep(device_id: i32) -> Result<ort::ep::ExecutionProviderDispatch> {
    Ok(ep::CUDA::default().with_device_id(device_id).build().error_on_failure())
}

#[cfg(not(feature = "cuda"))]
fn cuda_ep(_device_id: i32) -> Result<ort::ep::ExecutionProviderDispatch> {
    let _ = ep::CPU::default(); // keep the `ep` import used without the cuda feature
    bail!("DEVICE=cuda requested but this binary was built without the `cuda` cargo feature")
}
