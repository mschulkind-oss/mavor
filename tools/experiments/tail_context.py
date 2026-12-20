"""Research-only comparison. Run against an isolated, already-loaded CPU server.

Run: python3 tools/experiments/tail_context.py
Environment: TAIL_ENDPOINT (default http://127.0.0.1:38941).
Writes docs/reports/tail-context-results.json; never changes daemon settings.
"""
import array
import hashlib
import io
import json
import os
from pathlib import Path
import re
import time
import urllib.request
import wave

ROOT = Path(__file__).resolve().parents[2]
OUTPUT = ROOT / "docs/reports/tail-context-results.json"
ENDPOINT = os.environ.get("TAIL_ENDPOINT", "http://127.0.0.1:38941")
RATE = 16000


def normalized(text):
    return re.findall(r"\w+", text.lower())


def word_error_rate(reference, hypothesis):
    ref, hyp = normalized(reference), normalized(hypothesis)
    row = list(range(len(hyp) + 1))
    for i, a in enumerate(ref, 1):
        nxt = [i]
        for j, b in enumerate(hyp, 1):
            nxt.append(min(row[j] + 1, nxt[-1] + 1,
                           row[j - 1] + (a != b)))
        row = nxt
    return row[-1] / max(1, len(ref))


def lexical_merge(left, right):
    """Candidate: exact normalized suffix/prefix match, at least two words.

    Deliberately not the production StitchOverlappingTexts implementation.
    """
    a, b = left.split(), right.split()
    for size in range(min(len(a), len(b), 25), 1, -1):
        if normalized(" ".join(a[-size:])) == normalized(" ".join(b[:size])):
            return " ".join(a + b[size:])
    return " ".join(a + b)


def midpoint_merge(left, right, offset, seam):
    """Candidate: assign words by their temporal centers at an overlap seam."""
    if not left or not right:
        raise ValueError("word timings unavailable; do not invent alignment")
    kept = [w["word"].strip() for w in left
            if (w["start"] + w["end"]) / 2 < seam]
    kept += [w["word"].strip() for w in right
             if offset + (w["start"] + w["end"]) / 2 >= seam]
    return " ".join(kept)


def wav_bytes(pcm):
    out = io.BytesIO()
    with wave.open(out, "wb") as w:
        w.setparams((1, 2, RATE, 0, "NONE", "not compressed"))
        w.writeframes(pcm)
    return out.getvalue()


def load_pcm(name):
    path = ROOT / "test/fixtures" / name
    with wave.open(str(path)) as w:
        assert (w.getnchannels(), w.getsampwidth(), w.getframerate()) == (1, 2, RATE)
        pcm = w.readframes(w.getnframes())
    return pcm, hashlib.sha256(path.read_bytes()).hexdigest()


def cut(pcm, start, end=None):
    return pcm[round(start * RATE) * 2:
               None if end is None else round(end * RATE) * 2]


def attenuate(pcm, gain):
    import sys
    values = array.array("h", pcm)
    if sys.byteorder != "little":
        values.byteswap()
    values = array.array("h", (round(v * gain) for v in values))
    if sys.byteorder != "little":
        values.byteswap()
    return values.tobytes()


def request(pcm, route="/v1/audio/transcriptions"):
    boundary = "mavor-tail-context-research"
    fields = [("response_format", "verbose_json"),
              ("timestamp_granularities[]", "word")]
    body = b"".join(
        f'--{boundary}\r\nContent-Disposition: form-data; name="{k}"\r\n\r\n{v}\r\n'.encode()
        for k, v in fields)
    body += (f'--{boundary}\r\nContent-Disposition: form-data; name="file"; '
             'filename="experiment.wav"\r\nContent-Type: audio/wav\r\n\r\n').encode()
    body += wav_bytes(pcm) + f"\r\n--{boundary}--\r\n".encode()
    start = time.perf_counter()
    with urllib.request.urlopen(urllib.request.Request(
            ENDPOINT + route, data=body,
            headers={"Content-Type": f"multipart/form-data; boundary={boundary}"}),
            timeout=90) as response:
        result = json.load(response)
    return {"duration_s": len(pcm) / (2 * RATE),
            "request_ms": (time.perf_counter() - start) * 1000,
            "response": result}


def response_words(result):
    response = result["response"]
    words = response.get("words", [])
    if not words:
        words = [w for s in response.get("segments", []) for w in s.get("words", [])]
    return words


def compare_case(name, pcm, split, reference, a_text=""):
    b, c = cut(pcm, 0, split), cut(pcm, split)
    records = {"B": request(b), "C": request(c), "BC": request(pcm)}
    b_text = records["B"]["response"]["text"]
    rows = []

    def add(method, text, calls, status="measured"):
        text = " ".join((a_text + " " + text).split())
        rows.append({"method": method, "status": status, "text": text,
                     "wer": word_error_rate(reference, text),
                     "after_release_ms": sum(records[k]["request_ms"] for k in calls)})

    add("isolated-tail", b_text + " " + records["C"]["response"]["text"], ["C"])
    add("replace-full-B", records["BC"]["response"]["text"], ["BC"])
    for context in (2, 4, 8):
        offset = max(0, split - context)
        key = f"suffix-{context}s"
        records[key] = request(cut(pcm, offset))
        right = records[key]["response"]["text"]
        add(key + "-lexical", lexical_merge(b_text, right), [key])
        left_words, right_words = response_words(records["B"]), response_words(records[key])
        if left_words and right_words:
            text = midpoint_merge(left_words, right_words, offset, (offset + split) / 2)
            add(key + "-timestamp", text, [key])
        else:
            rows.append({"method": key + "-timestamp", "status": "unavailable: no word timings"})
    print(name, [(r["method"], round(r["wer"], 3)) for r in rows if "wer" in r], flush=True)
    return {"name": name, "split_s": split, "reference": reference,
            "pcm_sha256": hashlib.sha256(pcm).hexdigest(),
            "a_text": a_text, "records": records, "comparisons": rows}


def main():
    short, short_hash = load_pcm("real_speech.wav")
    long, long_hash = load_pcm("llm_prompt_68s.wav")
    reference = (ROOT / "test/fixtures/real_speech.wav.txt").read_text().strip()
    long_ref = (ROOT / "test/fixtures/llm_prompt_68s.wav.txt").read_text().strip()
    data = {"date": time.strftime("%Y-%m-%dT%H:%M:%S%z"),
            "runtime": "CrispASR v0.8.57 CPU, 4 threads, cohere-transcribe-2-nano-q8_0.gguf",
            "endpoint": ENDPOINT, "language": "auto (field omitted, matching daemon)",
            "fixture_sha256": {"real_speech.wav": short_hash, "llm_prompt_68s.wav": long_hash},
            "limitations": ["one pass per request, no latency distribution",
                             "CPU only; not host GPU latency",
                             "synthetic split positions, not actual daemon cuts",
                             "existing reference spelling differences count in WER",
                             "timestamp requests can cost more than text-only requests"],
            "runtime_archive_sha256": "fbe7f34ce647eb0c76e020bc2295c37d17ae8f166a3a9f009c16877aaec838d4",
            "model_sha256": hashlib.sha256((Path("/ctx/mavor-models/crisp/cohere-transcribe-2.0-nano") /
                                            "cohere-transcribe-2-nano-q8_0.gguf").read_bytes()).hexdigest(),
            "capability_probe": {}, "cases": []}
    # Record the actual response shape on both routes, not model-card capability.
    for route in ("/inference", "/v1/audio/transcriptions"):
        probe = request(short, route)
        data["capability_probe"][route] = probe
        print(route, "word_timings", len(response_words(probe)), flush=True)
    a_records = [request(cut(long, 0, 20)), request(cut(long, 20, 40))]
    data["long_prefix_records"] = a_records
    a_text = " ".join(r["response"]["text"] for r in a_records)
    cases = [
        ("speech-tail-2s", short, 18, reference, ""),
        ("quiet-tail-3s-gain-0.02", cut(short, 0, 17) + attenuate(cut(short, 17), 0.02),
         17, reference, ""),
        ("silence-tail-2s", short + b"\0" * (2 * RATE * 2), 20, reference, ""),
        ("long-repetition-tail", cut(long, 40), 25, long_ref, a_text),
        ("long-speech-tail-2.5s", cut(long, 40, 64), 21.5, long_ref, a_text),
    ]
    for args in cases:
        data["cases"].append(compare_case(*args))
        OUTPUT.write_text(json.dumps(data, indent=2) + "\n")
    print("Saved", OUTPUT.relative_to(ROOT), flush=True)


if __name__ == "__main__":
    main()
