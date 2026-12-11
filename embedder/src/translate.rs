//! German -> English query translation: Marian opus-mt-de-en (the ONNX export Xenova/opus-mt-de-en), always on
//! the CPU, behind a language gate.
//!
//! Marian translates everything as if it were German and turns English words into nonsense ("barn" becomes
//! "total"), so only text that lingua takes for German with at least `german_threshold` confidence is
//! translated. Beam search follows CTranslate2 (beam 4, at most 40 tokens, scores divided by the length), which
//! the Python service this replaces used; greedy decoding was clearly worse on the evaluation queries.
//!
//! Marian also relies on German capitalisation: typed in lowercase, 90 of the 223 German evaluation queries
//! came out differently and often as nonsense ("ente" became "member state", "welpe" "whiche"). Text without
//! case (all lower or all upper) is therefore detected in lowercase and translated with every word capitalised;
//! 193 of the 223 then translate as when written properly, the rest stay untranslated. Detection must not see the
//! capitalised text: lingua then takes 18 of 228 English queries for German.

use crate::engine::{load_session, EmbedError};
use anyhow::{anyhow, bail, Context, Result};
use lingua::{Language, LanguageDetector, LanguageDetectorBuilder};
use ort::{
    session::{Session, SessionInputValue},
    value::Tensor,
};
use std::collections::HashMap;
use std::path::Path;
use std::sync::{mpsc, Arc};
use tokenizers::{
    models::unigram::Unigram,
    normalizers::Precompiled,
    pre_tokenizers::{
        metaspace::{Metaspace, PrependScheme},
        sequence::Sequence,
        whitespace::WhitespaceSplit,
    },
    Tokenizer,
};
use tokio::sync::oneshot;

/// Longest accepted query in characters.
pub const MAX_CHARS: usize = 500;
const BEAM: usize = 4;
const MAX_STEPS: usize = 40;
/// Queries waiting for the translation thread; beyond that callers get `Overloaded`.
const QUEUE_CAPACITY: usize = 64;

type Job = (String, oneshot::Sender<std::result::Result<String, String>>);

pub struct Translator {
    detector: Arc<LanguageDetector>,
    threshold: f64,
    jobs: mpsc::SyncSender<Job>,
}

impl Translator {
    /// Blocking: loads the model from `dir`, translates a probe and starts the translation thread.
    pub fn load(env: &ort::environment::Environment, dir: &Path, threads: usize, threshold: f64) -> Result<Self> {
        let mut marian = Marian::load(env, dir, threads).with_context(|| {
            format!(
                "loading the translation model from {} (TRANSLATE_MODEL_DIR; scripts/download-model.sh fetches it)",
                dir.display()
            )
        })?;
        if !marian.translate("Hund am Strand")?.contains("beach") {
            bail!("translation probe failed: the model in {} does not translate German", dir.display());
        }
        let detector = LanguageDetectorBuilder::from_languages(&[Language::German, Language::English])
            .with_preloaded_language_models()
            .build();
        // lingua reports 0 for every language when its model crates do not match (lingua 1.7 with the 1.3 models
        // did that), which would silently switch translation off.
        if detector.compute_language_confidence("Hund am Strand", Language::German) < 0.5 {
            bail!("the language detector does not recognize German; check the lingua language model crates");
        }
        let (jobs, rx) = mpsc::sync_channel::<Job>(QUEUE_CAPACITY);
        std::thread::Builder::new()
            .name("translate".into())
            .spawn(move || {
                while let Ok((text, reply)) = rx.recv() {
                    let _ = reply.send(marian.translate(&text).map_err(|e| format!("{e:#}")));
                }
            })
            .context("spawning translation thread")?;
        Ok(Self { detector: Arc::new(detector), threshold, jobs })
    }

    /// The English text, or `None` if the text is not German (or translates to nothing).
    pub async fn translate(&self, text: String) -> std::result::Result<Option<String>, EmbedError> {
        let caseless = !(text.chars().any(char::is_uppercase) && text.chars().any(char::is_lowercase));
        let text = if caseless { text.to_lowercase() } else { text };
        let detector = self.detector.clone();
        let (text, german) = tokio::task::spawn_blocking(move || {
            let german = detector.compute_language_confidence(text.as_str(), Language::German);
            (text, german)
        })
        .await
        .map_err(|e| EmbedError::Internal(anyhow!("language detection failed: {e}")))?;
        if german < self.threshold {
            return Ok(None);
        }
        let text = if caseless { capitalise_words(&text) } else { text };
        let (reply, rx) = oneshot::channel();
        self.jobs.try_send((text, reply)).map_err(|e| match e {
            mpsc::TrySendError::Full(_) => EmbedError::Overloaded,
            mpsc::TrySendError::Disconnected(_) => EmbedError::Internal(anyhow!("translation thread is gone")),
        })?;
        match rx.await {
            Ok(Ok(english)) => Ok(Some(english).filter(|e| !e.is_empty())),
            Ok(Err(msg)) => Err(EmbedError::Internal(anyhow!(msg))),
            Err(_) => Err(EmbedError::Internal(anyhow!("translation thread dropped the request"))),
        }
    }
}

/// "hund am strand" -> "Hund Am Strand": wrong for the small words, but Marian gets the nouns, which carry the
/// meaning, right (218 of 223 queries as with proper case, against 214 when only the first letter is capitalised).
fn capitalise_words(text: &str) -> String {
    text.split_whitespace()
        .map(|w| {
            let mut c = w.chars();
            c.next().map(|f| f.to_uppercase().chain(c).collect()).unwrap_or_default()
        })
        .collect::<Vec<String>>()
        .join(" ")
}

/// The parts of sentencepiece's model.proto needed to rebuild the source tokenizer.
#[derive(Clone, PartialEq, prost::Message)]
struct SpmModel {
    #[prost(message, repeated, tag = "1")]
    pieces: Vec<SpmPiece>,
    #[prost(message, optional, tag = "3")]
    normalizer: Option<SpmNormalizer>,
}

#[derive(Clone, PartialEq, prost::Message)]
struct SpmPiece {
    #[prost(string, optional, tag = "1")]
    piece: Option<String>,
    #[prost(float, optional, tag = "2")]
    score: Option<f32>,
}

#[derive(Clone, PartialEq, prost::Message)]
struct SpmNormalizer {
    #[prost(bytes = "vec", optional, tag = "2")]
    precompiled_charsmap: Option<Vec<u8>>,
}

#[derive(serde::Deserialize)]
struct MarianConfig {
    decoder_start_token_id: i64,
    eos_token_id: i64,
    pad_token_id: i64,
}

/// Source tokenizer from source.spm. The export's tokenizer.json cannot be used: it segments with the joint
/// source+target vocabulary (and lacks the normalizer), which splits half of the evaluation queries differently
/// from sentencepiece, so the model would see token sequences it was not trained on.
fn source_tokenizer(spm: &[u8]) -> Result<Tokenizer> {
    let model = <SpmModel as prost::Message>::decode(spm).context("parsing source.spm")?;
    let vocab: Vec<(String, f64)> =
        model.pieces.into_iter().map(|p| (p.piece.unwrap_or_default(), p.score.unwrap_or_default() as f64)).collect();
    let unk = vocab.iter().position(|(p, _)| p == "<unk>").ok_or_else(|| anyhow!("source.spm has no <unk>"))?;
    let charsmap = model.normalizer.and_then(|n| n.precompiled_charsmap).unwrap_or_default();
    let mut tokenizer = Tokenizer::new(Unigram::from(vocab, Some(unk), false).map_err(|e| anyhow!("source.spm: {e}"))?);
    if !charsmap.is_empty() {
        tokenizer
            .with_normalizer(Some(Precompiled::from(&charsmap).map_err(|e| anyhow!("source.spm normalizer: {e}"))?));
    }
    tokenizer.with_pre_tokenizer(Some(Sequence::new(vec![
        WhitespaceSplit.into(),
        Metaspace::new('▁', PrependScheme::Always, true).into(),
    ])));
    Ok(tokenizer)
}

/// One candidate continuation of a beam.
#[derive(Clone, Copy)]
struct Candidate {
    score: f32,
    beam: usize,
    token: i64,
}

struct Marian {
    encoder: Session,
    decoder: Session,
    tokenizer: Tokenizer,
    ids: HashMap<String, i64>,
    pieces: Vec<String>,
    config: MarianConfig,
    /// Decoder inputs `past_key_values.*` with their [heads, head_dim].
    past: Vec<(String, [i64; 2])>,
}

impl Marian {
    fn load(env: &ort::environment::Environment, dir: &Path, threads: usize) -> Result<Self> {
        let read = |name: &str| std::fs::read(dir.join(name)).with_context(|| format!("reading {name}"));
        let config: MarianConfig = serde_json::from_slice(&read("config.json")?).context("config.json")?;
        let ids: HashMap<String, i64> = serde_json::from_slice(&read("vocab.json")?).context("vocab.json")?;
        let mut pieces = vec![String::new(); ids.len()];
        for (piece, &id) in &ids {
            *pieces.get_mut(id as usize).ok_or_else(|| anyhow!("vocab.json: id {id} out of range"))? = piece.clone();
        }
        let tokenizer = source_tokenizer(&read("source.spm")?)?;
        // Translation stays on the CPU even in a GPU sidecar: a query is a handful of tokens.
        let encoder = load_session(env, &dir.join("encoder_model.onnx"), threads, true)?;
        let decoder = load_session(env, &dir.join("decoder_model_merged.onnx"), threads, true)?;
        let past = decoder
            .inputs()
            .iter()
            .filter(|i| i.name().starts_with("past_key_values."))
            .map(|i| match i.dtype().tensor_shape().map(|s| s.to_vec()).as_deref() {
                Some(&[_, heads, _, dim]) if heads > 0 && dim > 0 => Ok((i.name().to_string(), [heads, dim])),
                other => Err(anyhow!("decoder input {} has unexpected shape {other:?}", i.name())),
            })
            .collect::<Result<Vec<_>>>()?;
        if past.is_empty() {
            bail!("decoder_model_merged.onnx has no past_key_values inputs");
        }
        Ok(Self { encoder, decoder, tokenizer, ids, pieces, config, past })
    }

    fn translate(&mut self, text: &str) -> Result<String> {
        let unk = self.ids.get("<unk>").copied().unwrap_or(1);
        let encoding = self.tokenizer.encode(text, false).map_err(|e| anyhow!("tokenizing: {e}"))?;
        let mut src: Vec<i64> = encoding.get_tokens().iter().map(|t| self.ids.get(t).copied().unwrap_or(unk)).collect();
        src.push(self.config.eos_token_id);
        let len = src.len() as i64;

        let hidden: Vec<f32> = {
            let ids = Tensor::from_array(([1, len], src.into_boxed_slice()))?;
            let mask = Tensor::from_array(([1, len], vec![1i64; len as usize].into_boxed_slice()))?;
            let out = self
                .encoder
                .run(ort::inputs!["input_ids" => ids, "attention_mask" => mask])
                .map_err(|e| anyhow!("encoder: {e}"))?;
            out["last_hidden_state"].try_extract_tensor::<f32>()?.1.to_vec()
        };
        let d_model = hidden.len() as i64 / len;

        // Generated tokens and summed log-probability per beam; the first step starts from one beam.
        let mut beams: Vec<(Vec<i64>, f32)> = vec![(Vec::new(), 0.0)];
        let mut past: Vec<(Vec<i64>, Vec<f32>)> =
            self.past.iter().map(|(_, [h, d])| (vec![1, *h, 0, *d], Vec::new())).collect();
        let mut finished: Vec<(f32, Vec<i64>)> = Vec::new();
        for step in 0..MAX_STEPS {
            let n = beams.len();
            let last: Vec<i64> =
                beams.iter().map(|(t, _)| t.last().copied().unwrap_or(self.config.decoder_start_token_id)).collect();
            let mut inputs: Vec<(String, SessionInputValue)> = vec![
                ("input_ids".into(), Tensor::from_array(([n as i64, 1], last.into_boxed_slice()))?.into()),
                (
                    "encoder_attention_mask".into(),
                    Tensor::from_array(([n as i64, len], vec![1i64; n * len as usize].into_boxed_slice()))?.into(),
                ),
                (
                    "encoder_hidden_states".into(),
                    Tensor::from_array(([n as i64, len, d_model], hidden.repeat(n).into_boxed_slice()))?.into(),
                ),
                ("use_cache_branch".into(), Tensor::from_array(([1], vec![step > 0].into_boxed_slice()))?.into()),
            ];
            for ((name, _), (shape, data)) in self.past.iter().zip(&past) {
                inputs
                    .push((name.clone(), Tensor::from_array((shape.clone(), data.clone().into_boxed_slice()))?.into()));
            }
            let out = self.decoder.run(inputs).map_err(|e| anyhow!("decoder: {e}"))?;
            let (_, logits) = out["logits"].try_extract_tensor::<f32>()?;
            let vocab = logits.len() / n;

            let mut top: Vec<Candidate> = Vec::with_capacity(2 * BEAM * n);
            for (beam, row) in logits.chunks_exact(vocab).enumerate() {
                // The pad token is never generated (CTranslate2 removes it from the vocabulary, Hugging Face
                // lists it in bad_words_ids), and the first token must not be EOS (min_decoding_length 1).
                let allowed = |t: usize| {
                    t as i64 != self.config.pad_token_id && (step > 0 || t as i64 != self.config.eos_token_id)
                };
                let max = row
                    .iter()
                    .enumerate()
                    .filter(|(t, _)| allowed(*t))
                    .map(|(_, &l)| l)
                    .fold(f32::NEG_INFINITY, f32::max);
                let log_z = max
                    + row
                        .iter()
                        .enumerate()
                        .filter(|(t, _)| allowed(*t))
                        .map(|(_, &l)| (l - max).exp())
                        .sum::<f32>()
                        .ln();
                let mut best: Vec<Candidate> = Vec::with_capacity(2 * BEAM + 1);
                for (t, &l) in row.iter().enumerate() {
                    let score = beams[beam].1 + l - log_z;
                    if allowed(t) && (best.len() < 2 * BEAM || score > best[best.len() - 1].score) {
                        let at = best.partition_point(|c| c.score >= score);
                        best.insert(at, Candidate { score, beam, token: t as i64 });
                        best.truncate(2 * BEAM);
                    }
                }
                top.extend(best);
            }
            top.sort_by(|a, b| b.score.total_cmp(&a.score));
            top.truncate(2 * BEAM);

            // The best BEAM candidates continue; one that ends (EOS, or the length limit) is moved to the
            // finished hypotheses and its place is taken by the next candidate that does not end.
            let last_step = step + 1 == MAX_STEPS;
            let mut next: Vec<Candidate> = Vec::with_capacity(BEAM);
            let mut spare = top.iter().skip(BEAM).filter(|c| c.token != self.config.eos_token_id);
            for c in &top[..BEAM.min(top.len())] {
                if c.token == self.config.eos_token_id || last_step {
                    let mut tokens = beams[c.beam].0.clone();
                    tokens.push(c.token);
                    finished.push((c.score / tokens.len() as f32, tokens));
                    next.extend(spare.next());
                } else {
                    next.push(*c);
                }
            }
            if finished.len() >= BEAM || last_step {
                break;
            }

            // Reorder the cache rows so that row i holds the history of new beam i. Once the cache is used, the
            // merged decoder returns the cross-attention (encoder) cache only as an empty placeholder; that
            // cache never changes, so the one passed in is kept.
            for ((name, _), (shape, data)) in self.past.iter().zip(past.iter_mut()) {
                let present = name.replacen("past_key_values", "present", 1);
                let (present_shape, present_data) = out[present.as_str()].try_extract_tensor::<f32>()?;
                let (mut new_shape, src) = if present_data.is_empty() {
                    (shape.clone(), data.as_slice())
                } else {
                    (present_shape.to_vec(), present_data)
                };
                let row = src.len() / new_shape[0] as usize;
                let gathered =
                    next.iter().flat_map(|c| src[c.beam * row..(c.beam + 1) * row].iter().copied()).collect();
                new_shape[0] = next.len() as i64;
                (*shape, *data) = (new_shape, gathered);
            }
            beams = next
                .iter()
                .map(|c| {
                    let mut tokens = beams[c.beam].0.clone();
                    tokens.push(c.token);
                    (tokens, c.score)
                })
                .collect();
        }

        let best =
            finished.into_iter().max_by(|a, b| a.0.total_cmp(&b.0)).map(|(_, tokens)| tokens).unwrap_or_default();
        let english: String = best
            .iter()
            .filter(|&&t| t != self.config.eos_token_id)
            .map(|&t| self.pieces[t as usize].as_str())
            .collect::<String>()
            .replace('▁', " ");
        Ok(english.trim().trim_end_matches('.').to_lowercase())
    }
}
