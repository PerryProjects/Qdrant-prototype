//! ONNX Runtime wrapper with dynamic batching.
//!
//! Each tower (vision, text) owns its session on a dedicated thread. Requests from any number of
//! concurrent callers are queued; the thread takes the first one, waits up to `batch_max_wait_ms` for
//! more (at most `max_batch_size`), runs them as ONE ONNX call and hands every caller its own row.
//! Results are L2-normalized.

use crate::config::{Config, Device};
use crate::{
    image_prep,
    text_prep::{Encoded, TextEncoder},
    translate::Translator,
};
use anyhow::{anyhow, bail, Context, Result};
use ort::{
    ep,
    session::{builder::GraphOptimizationLevel, Session},
    value::Tensor,
};
use std::sync::atomic::{AtomicU64, Ordering};
use std::sync::{mpsc, Arc, OnceLock};
use std::time::{Duration, Instant};
use tokio::sync::{oneshot, Semaphore};
use tokio::task::JoinSet;

/// Output names tried (in this order) when none is configured explicitly.
const PREFERRED_OUTPUTS: [&str; 4] = ["image_embeds", "text_embeds", "pooler_output", "sentence_embedding"];
/// Items waiting for inference per tower; beyond that callers get `Overloaded`. An image waits as a
/// 3x224x224 float tensor (about 600 KB), so the vision queue is much shorter than the text queue.
const IMAGE_QUEUE_CAPACITY: usize = 256;
const TEXT_QUEUE_CAPACITY: usize = 4096;
/// A batched run must reproduce the single-item run at least this closely (cosine similarity),
/// otherwise batching is switched off for that tower.
const BATCH_PARITY_MIN_COSINE: f32 = 0.999;

#[derive(Debug, Clone, serde::Serialize)]
pub struct Info {
    pub model: String,
    pub dim: usize,
    pub device: &'static str,
    pub image_size: u32,
    pub text_max_len: usize,
    pub max_image_batch: usize,
    pub max_text_batch: usize,
    pub max_request_items: usize,
    pub max_request_bytes: usize,
    /// Empty = translation off.
    pub translation_model: String,
    /// Multilingual text model of the e-mail templates; empty = off.
    pub doc_model: String,
    pub doc_dim: usize,
}

/// Errors caused by the caller's input (-> permanent) as opposed to internal failures.
#[derive(Debug)]
pub enum EmbedError {
    BadInput(String),
    /// The inference queue is full; retry later.
    Overloaded,
    Internal(anyhow::Error),
}

impl From<anyhow::Error> for EmbedError {
    fn from(e: anyhow::Error) -> Self {
        EmbedError::Internal(e)
    }
}

/// Counters per tower; mainly for tests and logs.
#[derive(Default, Debug)]
pub struct Stats {
    pub batches: AtomicU64,
    pub items: AtomicU64,
    pub max_batch_seen: AtomicU64,
}

impl Stats {
    fn record(&self, n: usize) {
        self.batches.fetch_add(1, Ordering::Relaxed);
        self.items.fetch_add(n as u64, Ordering::Relaxed);
        self.max_batch_seen.fetch_max(n as u64, Ordering::Relaxed);
    }
    pub fn snapshot(&self) -> (u64, u64, u64) {
        (
            self.batches.load(Ordering::Relaxed),
            self.items.load(Ordering::Relaxed),
            self.max_batch_seen.load(Ordering::Relaxed),
        )
    }
}

// ---------------------------------------------------------------------------------------------
// Batching machinery
// ---------------------------------------------------------------------------------------------

type Reply = oneshot::Sender<std::result::Result<Vec<f32>, String>>;

struct Job<I> {
    input: I,
    reply: Reply,
}

/// Runs a batch through the model and returns one raw (not yet normalized) row per input.
trait Runner<I>: Send + 'static {
    fn run(&mut self, inputs: &[I]) -> Result<Vec<Vec<f32>>>;
}

struct Batcher<I> {
    tx: mpsc::SyncSender<Job<I>>,
    stats: Arc<Stats>,
}

impl<I> Clone for Batcher<I> {
    fn clone(&self) -> Self {
        Self { tx: self.tx.clone(), stats: self.stats.clone() }
    }
}

impl<I: Send + 'static> Batcher<I> {
    fn spawn(name: &str, runner: impl Runner<I>, max_batch: usize, max_wait: Duration, capacity: usize) -> Self {
        let (tx, rx) = mpsc::sync_channel::<Job<I>>(capacity);
        let stats = Arc::new(Stats::default());
        let thread_stats = stats.clone();
        std::thread::Builder::new()
            .name(format!("infer-{name}"))
            .spawn(move || batch_loop(rx, runner, max_batch, max_wait, thread_stats))
            .expect("spawning inference thread");
        Self { tx, stats }
    }

    fn submit(
        &self,
        input: I,
    ) -> std::result::Result<oneshot::Receiver<std::result::Result<Vec<f32>, String>>, EmbedError> {
        let (reply, rx) = oneshot::channel();
        self.tx.try_send(Job { input, reply }).map_err(|e| match e {
            mpsc::TrySendError::Full(_) => EmbedError::Overloaded,
            mpsc::TrySendError::Disconnected(_) => EmbedError::Internal(anyhow!("inference thread is gone")),
        })?;
        Ok(rx)
    }

    async fn run(&self, input: I) -> std::result::Result<Vec<f32>, EmbedError> {
        let rx = self.submit(input)?;
        match rx.await {
            Ok(Ok(v)) => Ok(v),
            Ok(Err(msg)) => Err(EmbedError::Internal(anyhow!(msg))),
            Err(_) => Err(EmbedError::Internal(anyhow!("inference thread dropped the request"))),
        }
    }
}

fn batch_loop<I>(
    rx: mpsc::Receiver<Job<I>>,
    mut runner: impl Runner<I>,
    max_batch: usize,
    max_wait: Duration,
    stats: Arc<Stats>,
) {
    while let Ok(first) = rx.recv() {
        let mut jobs = vec![first];
        if max_batch > 1 {
            let deadline = Instant::now() + max_wait;
            while jobs.len() < max_batch {
                // With a zero timeout this still drains items that are already queued.
                match rx.recv_timeout(deadline.saturating_duration_since(Instant::now())) {
                    Ok(job) => jobs.push(job),
                    Err(_) => break,
                }
            }
        }
        let (inputs, replies): (Vec<I>, Vec<Reply>) = jobs.into_iter().map(|j| (j.input, j.reply)).unzip();
        stats.record(inputs.len());
        match runner.run(&inputs) {
            Ok(rows) if rows.len() == inputs.len() => {
                for (row, reply) in rows.into_iter().zip(replies) {
                    let _ = reply.send(l2_normalize(row).map_err(|e| e.to_string()));
                }
            }
            Ok(rows) => {
                let msg = format!("model returned {} rows for {} inputs", rows.len(), inputs.len());
                tracing::error!("{msg}");
                replies.into_iter().for_each(|r| drop(r.send(Err(msg.clone()))));
            }
            Err(e) => {
                let msg = format!("{e:#}");
                tracing::error!(batch = inputs.len(), error = %msg, "inference failed");
                replies.into_iter().for_each(|r| drop(r.send(Err(msg.clone()))));
            }
        }
    }
}

fn l2_normalize(mut v: Vec<f32>) -> Result<Vec<f32>> {
    let norm = v.iter().map(|x| x * x).sum::<f32>().sqrt();
    if !norm.is_finite() || norm == 0.0 {
        bail!("embedding has zero or non-finite norm");
    }
    v.iter_mut().for_each(|x| *x /= norm);
    Ok(v)
}

fn cosine(a: &[f32], b: &[f32]) -> f32 {
    a.iter().zip(b).map(|(x, y)| x * y).sum()
}

// ---------------------------------------------------------------------------------------------
// ONNX towers
// ---------------------------------------------------------------------------------------------

fn ort_err<E: std::fmt::Display>(ctx: &'static str) -> impl FnOnce(E) -> anyhow::Error {
    move |e| anyhow!("{ctx}: {e}")
}

/// Extracts a `[batch, D]` float output as one row per batch item.
fn extract_rows(outputs: &ort::session::SessionOutputs<'_>, name: &str, batch: usize) -> Result<Vec<Vec<f32>>> {
    let value = outputs.get(name).ok_or_else(|| anyhow!("output {name:?} missing from inference result"))?;
    let (shape, data) = value.try_extract_tensor::<f32>().map_err(ort_err("reading output tensor"))?;
    let dims: Vec<i64> = shape.iter().copied().collect();
    let d = match dims.as_slice() {
        [b, d] if *b as usize == batch && *d > 0 => *d as usize,
        [d] if batch == 1 && *d > 0 => *d as usize,
        _ => bail!(
            "output {name:?} has shape {dims:?}; expected [{batch}, D]. Set IMAGE_OUTPUT/TEXT_OUTPUT to the pooled embedding output"
        ),
    };
    Ok(data.chunks_exact(d).map(|c| c.to_vec()).collect())
}

struct VisionRunner {
    session: Session,
    output: String,
    size: i64,
}

impl Runner<Vec<f32>> for VisionRunner {
    fn run(&mut self, inputs: &[Vec<f32>]) -> Result<Vec<Vec<f32>>> {
        let b = inputs.len();
        let flat: Vec<f32> = inputs.iter().flat_map(|v| v.iter().copied()).collect();
        let tensor = Tensor::from_array(([b as i64, 3, self.size, self.size], flat.into_boxed_slice()))
            .map_err(ort_err("building pixel tensor"))?;
        let outputs = self.session.run(ort::inputs!["pixel_values" => tensor]).map_err(ort_err("vision inference"))?;
        extract_rows(&outputs, &self.output, b)
    }
}

struct TextRunner {
    session: Session,
    output: String,
    feeds_mask: bool,
    /// Items shorter than the longest of a batch are padded with it (only unpadded encodings differ in length).
    pad_id: i64,
}

impl Runner<Encoded> for TextRunner {
    fn run(&mut self, inputs: &[Encoded]) -> Result<Vec<Vec<f32>>> {
        let b = inputs.len();
        let width = inputs.iter().map(|e| e.input_ids.len()).max().unwrap_or(0);
        fn padded(v: &[i64], pad: i64, len: usize) -> impl Iterator<Item = i64> + '_ {
            v.iter().copied().chain(std::iter::repeat_n(pad, len - v.len()))
        }
        let ids: Vec<i64> = inputs.iter().flat_map(|e| padded(&e.input_ids, self.pad_id, width)).collect();
        let len = width as i64;
        let ids = Tensor::from_array(([b as i64, len], ids.into_boxed_slice()))
            .map_err(ort_err("building input_ids tensor"))?;
        let outputs = if self.feeds_mask {
            let mask: Vec<i64> = inputs.iter().flat_map(|e| padded(&e.attention_mask, 0, width)).collect();
            let mask = Tensor::from_array(([b as i64, len], mask.into_boxed_slice()))
                .map_err(ort_err("building attention_mask tensor"))?;
            self.session
                .run(ort::inputs!["input_ids" => ids, "attention_mask" => mask])
                .map_err(ort_err("text inference"))?
        } else {
            self.session.run(ort::inputs!["input_ids" => ids]).map_err(ort_err("text inference"))?
        };
        extract_rows(&outputs, &self.output, b)
    }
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
    names.first().map(|s| s.to_string()).ok_or_else(|| anyhow!("{what}: model has no outputs"))
}

static ENV: OnceLock<ort::environment::Environment> = OnceLock::new();

/// ONNX Runtime allows exactly one environment per process, so it is created once and
/// shared. The execution providers of the first call win.
pub fn environment(device: Device, cuda_device_id: i32) -> Result<&'static ort::environment::Environment> {
    if let Some(env) = ENV.get() {
        return Ok(env);
    }
    let mut builder = ort::init().with_name("embedder");
    if device == Device::Cuda {
        // error_on_failure: do not silently fall back to CPU when a GPU was requested.
        builder = builder.with_execution_providers([cuda_ep(cuda_device_id)?]);
    }
    let env = builder
        .build()
        .map_err(|e| anyhow!("initializing ONNX Runtime (is ORT_DYLIB_PATH set to libonnxruntime?): {e}"))?;
    Ok(ENV.get_or_init(|| env))
}

/// `cpu_only` ignores the execution providers of the environment (CUDA in a GPU sidecar).
pub(crate) fn load_session(
    env: &ort::environment::Environment,
    path: &std::path::Path,
    threads: usize,
    cpu_only: bool,
) -> Result<Session> {
    let mut builder = Session::builder(env)
        .map_err(ort_err("creating session builder"))?
        .with_optimization_level(GraphOptimizationLevel::Level3)
        .map_err(ort_err("setting optimization level"))?;
    if cpu_only {
        builder = builder
            .with_no_environment_execution_providers()
            .map_err(ort_err("disabling environment execution providers"))?;
    }
    if threads > 0 {
        builder = builder.with_intra_threads(threads).map_err(ort_err("setting threads"))?;
    }
    builder.commit_from_file(path).map_err(|e| anyhow!("loading model {}: {e}", path.display()))
}

/// Deterministic non-constant pattern in [-1, 1]; `seed` makes two probe images differ.
fn probe_pixels(size: u32, seed: f32) -> Vec<f32> {
    (0..3 * (size as usize).pow(2)).map(|i| (i as f32 * 0.37 + seed).sin()).collect()
}

/// Decides the effective batch size of a tower: runs two different probe items as one batch and
/// requires the first row to match the single-item result. Exports with a fixed batch dimension (or
/// numerically odd batching) fail this check and fall back to batch size 1.
fn effective_batch<I>(what: &str, wanted: usize, runner: &mut impl Runner<I>, single: &[f32], a: I, b: I) -> usize {
    if wanted <= 1 {
        return 1;
    }
    let verdict = runner.run(&[a, b]).and_then(|rows| {
        if rows.len() != 2 {
            bail!("returned {} rows for 2 inputs", rows.len());
        }
        let first = l2_normalize(rows[0].clone())?;
        let cos = cosine(&first, single);
        if cos < BATCH_PARITY_MIN_COSINE {
            bail!("batched result deviates from single-item result (cosine {cos:.5})");
        }
        Ok(())
    });
    match verdict {
        Ok(()) => wanted,
        Err(e) => {
            tracing::warn!(tower = what, error = %format!("{e:#}"), "batched inference not usable with this model export; batch size 1");
            1
        }
    }
}

// ---------------------------------------------------------------------------------------------
// Engine
// ---------------------------------------------------------------------------------------------

pub struct Engine {
    cfg: Config,
    vision: Batcher<Vec<f32>>,
    text: Batcher<Encoded>,
    encoder: TextEncoder,
    preprocess_slots: Arc<Semaphore>,
    translator: Option<Translator>,
    docs: Option<Docs>,
    pub info: Info,
}

/// The multilingual text model of the e-mail templates: its own session, tokenizer and batcher.
struct Docs {
    name: String,
    dim: usize,
    batcher: Batcher<Encoded>,
    encoder: TextEncoder,
}

impl Docs {
    fn load(env: &ort::environment::Environment, dir: &std::path::Path, cfg: &Config, wait: Duration) -> Result<Self> {
        let session = load_session(env, &dir.join("model.onnx"), cfg.intra_threads, false)?;
        let inputs: Vec<&str> = session.inputs().iter().map(|i| i.name()).collect();
        if inputs != ["input_ids", "attention_mask"] {
            bail!("document model must have the inputs input_ids and attention_mask; found {inputs:?}");
        }
        let encoder = TextEncoder::from_file(&dir.join("tokenizer.json"), cfg.doc_max_len, false, None)?.unpadded();
        let mut runner = TextRunner {
            output: pick_output(&session, &Some("sentence_embedding".into()), "document model")?,
            session,
            feeds_mask: true,
            pad_id: encoder.pad_id(),
        };
        let probe = encoder.encode("Black Friday sale")?;
        let single = l2_normalize(runner.run(std::slice::from_ref(&probe))?.remove(0)).context("document probe")?;
        let longer = encoder.encode("a longer second probe, so that the batch needs padding")?;
        let batch = effective_batch("docs", cfg.max_batch_size, &mut runner, &single, probe, longer);
        let name = dir.file_name().map(|n| n.to_string_lossy().into_owned()).unwrap_or_default();
        let batcher = Batcher::spawn("docs", runner, batch, wait, TEXT_QUEUE_CAPACITY);
        Ok(Self { name, dim: single.len(), batcher, encoder })
    }
}

impl Engine {
    /// Blocking: loads the models, probes them and starts the inference threads. Must be called
    /// from a context where blocking is fine (`spawn_blocking` or a plain thread).
    pub fn load(cfg: Config) -> Result<Self> {
        let env = environment(cfg.device, cfg.cuda_device_id)?;

        let vision_session = load_session(env, &cfg.vision_model, cfg.intra_threads, false)?;
        let text_session = load_session(env, &cfg.text_model, cfg.intra_threads, false)?;
        let text_inputs: Vec<String> = text_session.inputs().iter().map(|i| i.name().to_string()).collect();
        if !text_inputs.iter().any(|n| n == "input_ids") {
            bail!("text model must have an `input_ids` input; found {text_inputs:?}");
        }
        let feeds_mask = text_inputs.iter().any(|n| n == "attention_mask");
        if let Some(extra) = text_inputs.iter().find(|n| *n != "input_ids" && *n != "attention_mask") {
            bail!("text model has unsupported input {extra:?} (supported: input_ids, attention_mask)");
        }
        let vision_inputs: Vec<&str> = vision_session.inputs().iter().map(|i| i.name()).collect();
        if vision_inputs != ["pixel_values"] {
            bail!("vision model must have exactly one input `pixel_values`; found {vision_inputs:?}");
        }

        let mut vision = VisionRunner {
            output: pick_output(&vision_session, &cfg.image_output, "vision model")?,
            session: vision_session,
            size: cfg.image_size as i64,
        };
        let encoder = TextEncoder::from_file(&cfg.tokenizer, cfg.text_max_len, cfg.text_lowercase, cfg.pad_token_id)?;
        let mut text = TextRunner {
            output: pick_output(&text_session, &cfg.text_output, "text model")?,
            session: text_session,
            feeds_mask,
            pad_id: encoder.pad_id(),
        };

        // Probe both towers once (single item): determines the embedding size and fails fast if the
        // towers do not agree (e.g. mismatched exports).
        let img_probe = probe_pixels(cfg.image_size, 0.0);
        let img_single =
            l2_normalize(vision.run(std::slice::from_ref(&img_probe))?.remove(0)).context("vision probe")?;
        let txt_probe = encoder.encode("probe")?;
        let txt_single = l2_normalize(text.run(std::slice::from_ref(&txt_probe))?.remove(0)).context("text probe")?;
        if img_single.len() != txt_single.len() {
            bail!(
                "vision tower produces {} dims but text tower {}; they must come from the same model",
                img_single.len(),
                txt_single.len()
            );
        }
        let dim = img_single.len();

        let image_batch = effective_batch(
            "vision",
            cfg.max_batch_size,
            &mut vision,
            &img_single,
            img_probe,
            probe_pixels(cfg.image_size, 1.7),
        );
        let text_batch = effective_batch(
            "text",
            cfg.max_batch_size,
            &mut text,
            &txt_single,
            txt_probe,
            encoder.encode("a second, different probe text")?,
        );

        let translator = cfg
            .translate_model_dir
            .as_deref()
            .map(|dir| Translator::load(env, dir, cfg.translate_threads, cfg.german_threshold))
            .transpose()?;

        let wait = Duration::from_millis(cfg.batch_max_wait_ms);
        let docs = cfg.doc_model_dir.as_deref().map(|dir| Docs::load(env, dir, &cfg, wait)).transpose()?;
        let info = Info {
            model: cfg.model_name.clone(),
            dim,
            device: if cfg.device == Device::Cuda { "cuda" } else { "cpu" },
            image_size: cfg.image_size,
            text_max_len: cfg.text_max_len,
            max_image_batch: image_batch,
            max_text_batch: text_batch,
            max_request_items: cfg.max_request_items,
            max_request_bytes: cfg.max_request_bytes,
            translation_model: cfg
                .translate_model_dir
                .as_deref()
                .and_then(|d| d.file_name())
                .map(|n| n.to_string_lossy().into_owned())
                .unwrap_or_default(),
            doc_model: docs.as_ref().map(|d| d.name.clone()).unwrap_or_default(),
            doc_dim: docs.as_ref().map_or(0, |d| d.dim),
        };
        let slots = std::thread::available_parallelism().map(|n| n.get()).unwrap_or(2);
        Ok(Engine {
            vision: Batcher::spawn("vision", vision, image_batch, wait, IMAGE_QUEUE_CAPACITY),
            text: Batcher::spawn("text", text, text_batch, wait, TEXT_QUEUE_CAPACITY),
            encoder,
            preprocess_slots: Arc::new(Semaphore::new(slots)),
            translator,
            docs,
            info,
            cfg,
        })
    }

    /// `None` when translation is off (TRANSLATE_MODEL_DIR not set).
    pub fn translator(&self) -> Option<&Translator> {
        self.translator.as_ref()
    }

    pub fn image_stats(&self) -> (u64, u64, u64) {
        self.vision.stats.snapshot()
    }

    pub fn text_stats(&self) -> (u64, u64, u64) {
        self.text.stats.snapshot()
    }

    /// Embeds encoded images. Results are in input order; undecodable images yield `BadInput`
    /// without affecting the others. Decoding runs in parallel and each image is queued for inference
    /// as soon as it is ready, so it can be batched with other callers' images.
    pub async fn embed_images(&self, images: Vec<Vec<u8>>) -> Vec<std::result::Result<Vec<f32>, EmbedError>> {
        let n = images.len();
        let mut set = JoinSet::new();
        for (i, bytes) in images.into_iter().enumerate() {
            let slots = self.preprocess_slots.clone();
            let batcher = self.vision.clone();
            let (size, mean, std) = (self.cfg.image_size, self.cfg.image_mean, self.cfg.image_std);
            set.spawn(async move {
                let pixels = {
                    let _slot = slots.acquire_owned().await.expect("semaphore is never closed");
                    tokio::task::spawn_blocking(move || image_prep::preprocess(&bytes, size, mean, std)).await
                };
                let result = match pixels {
                    Ok(Ok(p)) => batcher.run(p).await,
                    Ok(Err(e)) => Err(EmbedError::BadInput(e.to_string())),
                    Err(e) => Err(EmbedError::Internal(anyhow!("image preprocessing task failed: {e}"))),
                };
                (i, result)
            });
        }
        collect_in_order(n, set).await
    }

    /// Embeds texts; empty texts yield `BadInput`. Results are in input order.
    pub async fn embed_texts(&self, texts: Vec<String>) -> Vec<std::result::Result<Vec<f32>, EmbedError>> {
        embed_with(&self.encoder, &self.text, texts).await
    }

    /// Embeds texts with the document model; `None` when the sidecar has none.
    pub async fn embed_documents(&self, texts: Vec<String>) -> Option<Vec<std::result::Result<Vec<f32>, EmbedError>>> {
        let docs = self.docs.as_ref()?;
        Some(embed_with(&docs.encoder, &docs.batcher, texts).await)
    }
}

async fn embed_with(
    encoder: &TextEncoder,
    batcher: &Batcher<Encoded>,
    texts: Vec<String>,
) -> Vec<std::result::Result<Vec<f32>, EmbedError>> {
    let n = texts.len();
    let mut set = JoinSet::new();
    for (i, text) in texts.into_iter().enumerate() {
        let submitted = if text.trim().is_empty() {
            Err(EmbedError::BadInput("text must not be empty".into()))
        } else {
            encoder.encode(&text).map_err(EmbedError::Internal).and_then(|enc| batcher.submit(enc))
        };
        set.spawn(async move {
            let result = match submitted {
                Ok(rx) => match rx.await {
                    Ok(Ok(v)) => Ok(v),
                    Ok(Err(msg)) => Err(EmbedError::Internal(anyhow!(msg))),
                    Err(_) => Err(EmbedError::Internal(anyhow!("inference thread dropped the request"))),
                },
                Err(e) => Err(e),
            };
            (i, result)
        });
    }
    collect_in_order(n, set).await
}

async fn collect_in_order(
    n: usize,
    mut set: JoinSet<(usize, std::result::Result<Vec<f32>, EmbedError>)>,
) -> Vec<std::result::Result<Vec<f32>, EmbedError>> {
    let mut out: Vec<Option<std::result::Result<Vec<f32>, EmbedError>>> = (0..n).map(|_| None).collect();
    while let Some(joined) = set.join_next().await {
        match joined {
            Ok((i, r)) => out[i] = Some(r),
            Err(e) => tracing::error!(error = %e, "embedding task panicked"),
        }
    }
    out.into_iter().map(|r| r.unwrap_or_else(|| Err(EmbedError::Internal(anyhow!("embedding task failed"))))).collect()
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
