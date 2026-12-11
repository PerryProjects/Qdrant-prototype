//! Text tokenization: optional lowercasing, tokenizer-defined special tokens, truncation
//! that keeps the closing special token, and right-padding to a fixed length (or none: the runner then pads a batch
//! to its longest item).

use anyhow::{anyhow, Result};
use std::path::Path;
use tokenizers::{Tokenizer, TruncationParams};

pub struct TextEncoder {
    tokenizer: Tokenizer,
    max_len: usize,
    lowercase: bool,
    pad_id: i64,
    fixed: bool,
}

pub struct Encoded {
    pub input_ids: Vec<i64>,
    pub attention_mask: Vec<i64>,
}

impl TextEncoder {
    pub fn from_file(path: &Path, max_len: usize, lowercase: bool, pad_id: Option<u32>) -> Result<Self> {
        let tokenizer = Tokenizer::from_file(path).map_err(|e| anyhow!("loading tokenizer {}: {e}", path.display()))?;
        Self::new(tokenizer, max_len, lowercase, pad_id)
    }

    pub fn new(mut tokenizer: Tokenizer, max_len: usize, lowercase: bool, pad_id: Option<u32>) -> Result<Self> {
        // Padding and truncation are handled here so behaviour does not depend on whatever
        // defaults are baked into tokenizer.json.
        tokenizer.with_padding(None);
        tokenizer
            .with_truncation(Some(TruncationParams { max_length: max_len, ..Default::default() }))
            .map_err(|e| anyhow!("configuring truncation: {e}"))?;
        let pad_id = pad_id
            .or_else(|| tokenizer.token_to_id("<pad>"))
            .or_else(|| tokenizer.get_padding().map(|p| p.pad_id))
            .unwrap_or(0);
        Ok(Self { tokenizer, max_len, lowercase, pad_id: pad_id as i64, fixed: true })
    }

    /// Leaves encodings at their own length (at most max_len) instead of padding them to max_len.
    pub fn unpadded(mut self) -> Self {
        self.fixed = false;
        self
    }

    pub fn pad_id(&self) -> i64 {
        self.pad_id
    }

    pub fn encode(&self, text: &str) -> Result<Encoded> {
        let text = if self.lowercase { text.to_lowercase() } else { text.to_string() };
        let enc = self.tokenizer.encode(text.as_str(), true).map_err(|e| anyhow!("tokenizing: {e}"))?;
        let mut ids: Vec<i64> = enc.get_ids().iter().map(|&i| i as i64).collect();
        ids.truncate(self.max_len);
        let real = ids.len();
        let mut mask = vec![1i64; real];
        if self.fixed {
            ids.resize(self.max_len, self.pad_id);
            mask.resize(self.max_len, 0);
        }
        Ok(Encoded { input_ids: ids, attention_mask: mask })
    }
}

#[cfg(test)]
mod tests {
    use super::*;
    use tokenizers::models::wordlevel::WordLevel;
    use tokenizers::pre_tokenizers::whitespace::Whitespace;
    use tokenizers::processors::template::TemplateProcessing;

    fn tiny() -> Tokenizer {
        let vocab = [("<pad>", 0u32), ("<unk>", 1), ("<eos>", 2), ("hund", 3), ("katze", 4), ("dog", 5)]
            .into_iter()
            .map(|(k, v)| (k.to_string(), v))
            .collect();
        let model = WordLevel::builder().vocab(vocab).unk_token("<unk>".into()).build().unwrap();
        let mut t = Tokenizer::new(model);
        t.with_pre_tokenizer(Some(Whitespace {}));
        t.with_post_processor(Some(
            TemplateProcessing::builder()
                .try_single("$A <eos>")
                .unwrap()
                .special_tokens(vec![("<eos>", 2)])
                .build()
                .unwrap(),
        ));
        t
    }

    #[test]
    fn pads_to_fixed_length_with_mask() {
        let e = TextEncoder::new(tiny(), 6, true, None).unwrap();
        let r = e.encode("Hund Katze").unwrap();
        assert_eq!(r.input_ids, vec![3, 4, 2, 0, 0, 0]);
        assert_eq!(r.attention_mask, vec![1, 1, 1, 0, 0, 0]);
    }

    #[test]
    fn lowercases_when_enabled() {
        let e = TextEncoder::new(tiny(), 4, true, None).unwrap();
        assert_eq!(e.encode("HUND").unwrap().input_ids[0], 3);
        let e = TextEncoder::new(tiny(), 4, false, None).unwrap();
        assert_eq!(e.encode("HUND").unwrap().input_ids[0], 1); // <unk>
    }

    #[test]
    fn truncation_keeps_closing_special_token() {
        let e = TextEncoder::new(tiny(), 3, true, None).unwrap();
        let r = e.encode("hund katze dog hund hund").unwrap();
        assert_eq!(r.input_ids, vec![3, 4, 2]);
        assert_eq!(r.attention_mask, vec![1, 1, 1]);
    }

    #[test]
    fn unpadded_keeps_the_length() {
        let e = TextEncoder::new(tiny(), 6, true, None).unwrap().unpadded();
        let r = e.encode("hund").unwrap();
        assert_eq!(r.input_ids, vec![3, 2]);
        assert_eq!(r.attention_mask, vec![1, 1]);
    }

    #[test]
    fn explicit_pad_id_wins() {
        let e = TextEncoder::new(tiny(), 4, true, Some(9)).unwrap();
        assert_eq!(e.encode("dog").unwrap().input_ids, vec![5, 2, 9, 9]);
    }
}
