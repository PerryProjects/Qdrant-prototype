"""Query translation service: German to English with Marian (opus-mt-de-en, run by CTranslate2 on the CPU).

    POST /translate  {"text": "Hund am Strand"}  ->  {"translation": "dog on the beach", "language": "de"}
    GET  /health

Marian translates everything it gets as if it were German and turns English words into nonsense ("barn" became
"total", "deer" "of the"), so a language detector decides first: only text that is German with at least
GERMAN_THRESHOLD (default 0.5) probability is translated; anything else comes back unchanged with "language":"other".
`python server.py --selftest` checks both paths and is run when the image is built.
"""
import json
import os
import sys
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer

import ctranslate2
import sentencepiece as spm
from lingua import Language, LanguageDetectorBuilder

MODEL = os.environ.get("MODEL_DIR", "/model")
THRESHOLD = float(os.environ.get("GERMAN_THRESHOLD", "0.5"))
MAX_TEXT = 500
translator = ctranslate2.Translator(
    MODEL, device="cpu", inter_threads=int(os.environ.get("INTER_THREADS", "2")),
    intra_threads=int(os.environ.get("INTRA_THREADS", "2")),
)
source = spm.SentencePieceProcessor(f"{MODEL}/source.spm")
target = spm.SentencePieceProcessor(f"{MODEL}/target.spm")
detector = LanguageDetectorBuilder.from_languages(Language.GERMAN, Language.ENGLISH).build()


def is_german(text: str) -> bool:
    confidence = {c.language: c.value for c in detector.compute_language_confidence_values(text)}
    return confidence.get(Language.GERMAN, 0.0) >= THRESHOLD


def translate(text: str) -> tuple[str, str]:
    """Returns (text to use, "de" if it was translated else "other")."""
    if not is_german(text):
        return text, "other"
    tokens = source.encode(text, out_type=str) + ["</s>"]
    result = translator.translate_batch([tokens], beam_size=4, max_decoding_length=40)[0]
    english = target.decode(result.hypotheses[0]).strip().rstrip(".").lower()
    return (english, "de") if english else (text, "other")


class Handler(BaseHTTPRequestHandler):
    def _reply(self, status: int, body: dict) -> None:
        data = json.dumps(body, ensure_ascii=False).encode()
        self.send_response(status)
        self.send_header("Content-Type", "application/json")
        self.send_header("Content-Length", str(len(data)))
        self.end_headers()
        self.wfile.write(data)

    def do_GET(self) -> None:  # noqa: N802 (the name is the http.server protocol)
        self._reply(200, {"status": "ok"}) if self.path == "/health" else self._reply(404, {"error": "not found"})

    def do_POST(self) -> None:  # noqa: N802
        if self.path != "/translate":
            return self._reply(404, {"error": "not found"})
        try:
            length = int(self.headers.get("Content-Length", "0"))
            text = json.loads(self.rfile.read(min(length, 4096)))["text"].strip()
        except (ValueError, KeyError, AttributeError, TypeError):
            return self._reply(400, {"error": 'expected {"text": "..."}'})
        if not text or len(text) > MAX_TEXT:
            return self._reply(400, {"error": f"text must have 1 to {MAX_TEXT} characters"})
        english, language = translate(text)
        self._reply(200, {"translation": english, "language": language})

    def log_message(self, *_args) -> None:  # one line per request would drown the logs of a search-as-you-type
        pass


def selftest() -> None:
    # German is translated (only a key word is checked: builds of CTranslate2 differ in the wording); English and
    # other text must come back unchanged.
    german = {"Hund am Strand": "beach", "Segelboot auf dem Meer": "sea"}
    other = ["red sports car", "barn", "deer"]
    for text, key in german.items():
        got = translate(text)
        print(f"{text!r} -> {got}")
        if got[1] != "de" or key not in got[0]:
            sys.exit(f"FAILED: {text!r} must be translated and contain {key!r}")
    for text in other:
        got = translate(text)
        print(f"{text!r} -> {got}")
        if got != (text, "other"):
            sys.exit(f"FAILED: {text!r} must come back unchanged")
    print("selftest ok")


if __name__ == "__main__":
    if "--selftest" in sys.argv:
        selftest()
    else:
        ThreadingHTTPServer(("0.0.0.0", 8000), Handler).serve_forever()
