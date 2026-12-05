"""Benchmark a local Ollama model with a synthetic dynasty-football fixture.

Start Ollama and run 'ollama pull qwen3.6:35b-a3b' once, then run
'python3 scripts/benchmark_local_model.py'. Use --model to compare tags.
Repeat with identical flags to compare unloaded and already-loaded runs.
"""

import argparse
import json
import sys
import time
from urllib.error import HTTPError, URLError
from urllib.request import ProxyHandler, Request, build_opener

PROMPT = """Compute 2026 standings from this synthetic MFL fixture.
Only count games in 2026 with status final. Each row is a league game
between two franchises. Record wins, losses, ties, and points for each of
the three franchises, preserving their four-character string IDs.
Sort by wins descending, then points for descending, then ID ascending.

season,status,home,away,home_score,away_score
2026,final,0005,0012,110.5,101.25
2026,final,0002,0005,98,98
2026,final,0012,0002,105.25,100.5
2026,scheduled,0005,0002,0,0
2025,final,0005,0012,80,120

Return a JSON object with a single key "standings". Each array element
must have the keys "id", "wins", "losses", "ties", and "points_for".
"""

EXPECTED = {
    "standings": [
        {"id": "0005", "wins": 1, "losses": 0, "ties": 1, "points_for": 208.5},
        {"id": "0012", "wins": 1, "losses": 1, "ties": 0, "points_for": 206.5},
        {"id": "0002", "wins": 0, "losses": 1, "ties": 1, "points_for": 198.5},
    ]
}


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--model", default="qwen3.6:35b-a3b")
    parser.add_argument("--think", action="store_true", help="Enable model thinking")
    args = parser.parse_args()

    payload = {
        "model": args.model,
        "messages": [{"role": "user", "content": PROMPT}],
        "format": "json",
        "stream": False,
        "think": args.think,
        "options": {"temperature": 0, "num_ctx": 4096, "num_predict": 2048},
    }
    request = Request(
        "http://127.0.0.1:11434/api/chat",
        data=json.dumps(payload).encode("utf-8"),
        headers={"Content-Type": "application/json"},
    )

    start = time.perf_counter()
    try:
        with build_opener(ProxyHandler({})).open(request, timeout=300) as response:
            result = json.load(response)
    except HTTPError as error:
        detail = error.read(2048).decode("utf-8", errors="replace")
        print(f"Ollama returned HTTP {error.code}: {detail}", file=sys.stderr)
        return 1
    except (URLError, OSError, ValueError) as error:
        print(f"Ollama request failed: {error}", file=sys.stderr)
        return 1
    elapsed = time.perf_counter() - start

    duration = result.get("eval_duration", 0)
    tokens = result.get("eval_count", 0)
    rate = f"{tokens * 1e9 / duration:.1f}" if duration > 0 else "unavailable"
    load_seconds = result.get("load_duration", 0) / 1e9
    print(f"{args.model} | thinking={args.think} | wall={elapsed:.2f}s"
          f" | load={load_seconds:.2f}s | generated={tokens} tokens | tok/s={rate}")

    content = result.get("message", {}).get("content", "")
    try:
        answer = json.loads(content)
    except (TypeError, ValueError):
        answer = None
    if result.get("done") is not True or result.get("done_reason") == "length":
        print("FAIL: Ollama did not finish the answer.", file=sys.stderr)
    elif answer == EXPECTED and all(
        type(row[key]) is int
        for row in answer["standings"]
        for key in ("wins", "losses", "ties")
    ):
        print("PASS: standings match the expected result.")
        return 0
    else:
        print("FAIL: standings differ from the expected result.", file=sys.stderr)

    print(f"Expected: {json.dumps(EXPECTED)}\nReceived: {content}", file=sys.stderr)
    return 1


if __name__ == "__main__":
    sys.exit(main())
