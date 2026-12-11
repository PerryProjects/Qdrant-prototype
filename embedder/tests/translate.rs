//! Translation tests against the real Marian model. Skipped unless ORT_DYLIB_PATH and TRANSLATE_MODEL_DIR (the
//! directory scripts/download-model.sh fills, e.g. models/opus-mt-de-en) are set.

use embedder::config::Device;
use embedder::engine::environment;
use embedder::translate::Translator;
use std::time::Instant;

fn translator() -> Option<Translator> {
    let (Ok(_), Ok(dir)) = (std::env::var("ORT_DYLIB_PATH"), std::env::var("TRANSLATE_MODEL_DIR")) else {
        eprintln!("ORT_DYLIB_PATH or TRANSLATE_MODEL_DIR not set; skipping");
        return None;
    };
    let env = environment(Device::Cpu, 0).expect("ONNX Runtime");
    let threads = std::env::var("TRANSLATE_THREADS").map_or(2, |t| t.parse().unwrap());
    Some(Translator::load(env, dir.as_ref(), threads, 0.5).expect("load translator"))
}

// German is translated (only a key word is checked, as in the Python service it replaces); English must come
// back unchanged.
#[tokio::test]
async fn selftest() {
    let Some(t) = translator() else { return };
    // Typed without case ("welpe" once became "whiche").
    for (german, key) in [
        ("Hund am Strand", "beach"),
        ("Segelboot auf dem Meer", "sea"),
        ("welpe", "pupp"),
        ("ENTE", "duck"),
        ("hund am strand", "beach"),
    ] {
        let english = t.translate(german.into()).await.unwrap();
        assert!(english.as_deref().is_some_and(|e| e.contains(key)), "{german:?} -> {english:?}");
    }
    for text in ["red sports car", "barn", "deer", "RED SPORTS CAR"] {
        assert_eq!(t.translate(text.into()).await.unwrap(), None, "{text:?} must not be translated");
    }
}

/// Compares with the outputs of the Python service (CTranslate2): TRANSLATE_REFERENCE is a JSON object
/// {query: [output, "de" | "other"]}.
///   TRANSLATE_REFERENCE=ref.json cargo test --release --test translate -- --ignored --nocapture
#[tokio::test]
#[ignore]
async fn agreement_with_reference() {
    let Some(t) = translator() else { return };
    let path = std::env::var("TRANSLATE_REFERENCE").expect("TRANSLATE_REFERENCE");
    let reference: std::collections::BTreeMap<String, (String, String)> =
        serde_json::from_str(&std::fs::read_to_string(path).unwrap()).unwrap();
    let (mut same, mut gate, mut ms, mut ms_de) = (0, 0, Vec::new(), Vec::new());
    for (query, (want, want_lang)) in &reference {
        let start = Instant::now();
        let got = t.translate(query.clone()).await.unwrap();
        ms.push(start.elapsed().as_secs_f64() * 1000.0);
        let lang = if got.is_some() { "de" } else { "other" };
        if got.is_some() {
            ms_de.push(ms[ms.len() - 1]);
        }
        let got = got.unwrap_or_else(|| query.clone());
        gate += usize::from(lang == want_lang);
        if got == *want && lang == want_lang {
            same += 1;
        } else {
            println!("DIFF {query:?}: python {want:?} ({want_lang}), rust {got:?} ({lang})");
        }
    }
    let n = reference.len();
    let pct = |mut v: Vec<f64>| {
        v.sort_by(f64::total_cmp);
        format!("median {:.1} ms, p95 {:.1} ms", v[v.len() / 2], v[v.len() * 95 / 100])
    };
    println!("same output {same}/{n}, same gate decision {gate}/{n}");
    println!("latency all queries: {}; translated queries only: {}", pct(ms), pct(ms_de));
}
