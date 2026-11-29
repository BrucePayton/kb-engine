"""Offline recall and opt-in model comparison against an exported sematica_test2 backend.

Run with the reference project's Python environment. Only synthetic source text enters
the model requests. Gold annotations are used after ranking and proof generation.
"""
import argparse
import asyncio
from collections import Counter
import json
import os
from pathlib import Path
import sys
import time

GOLD = Path(__file__).resolve().parents[2] / "internal/application/conflict/testdata/cross_document_gold.json"


class QuotaExhausted(RuntimeError):
    pass


async def evaluate(samples, mixed, live, budget, client):
    from conflict.application.original_pair_scope import (
        PairReadings, finding, make_plan, make_prompt, proof_inputs, reading_judgment,
    )
    from conflict.detection.adjudication.protocol32 import adjudicate
    from conflict.detection.prompt_templates import prompt_text

    docs = {s["id"] + side: {"id": s["id"] + side, "title": s[side]["title"],
                              "content": s[side]["body"]} for s in samples for side in ("a", "b")}
    snapshot = {"documents": list(docs.values()), "wiki_pages": list(docs.values()),
                "pages": [{"page_id": k, "source_refs": [k], "chunk_refs": [k]} for k in docs],
                "chunks": [{"document_id": k, "chunk_id": k, "content": d["content"]}
                           for k, d in docs.items()]}
    label = "mixed" if mixed else samples[0]["id"]
    ledger, fragments = make_plan(label, snapshot, [], budget)
    pairs = ledger["selected"]
    counts = Counter()
    checks = {s["id"]: {"recalled": False, "confirmed": False, "verified_evidence": False} for s in samples}
    started = time.monotonic()

    def gold_match(pair):
        texts = {fragments[pair[d + "_fragment_id"]]["document_id"]:
                 fragments[pair[d + "_fragment_id"]]["text"] for d in ("left", "right")}
        return next((s for s in samples if all(anchor in texts.get(s["id"] + side, "")
                    for side, anchor in zip(("a", "b"), s["anchors"]))), None)

    for pair in pairs:
        sample = gold_match(pair)
        if sample:
            checks[sample["id"]]["recalled"] = True

    async def complete(stage, system, payload):
        counts["calls"] += 1
        body = {"model": os.environ["CONFLICT_EVAL_MODEL"], "temperature": 0, "max_tokens": 4096, "enable_thinking": False,
                "response_format": {"type": "json_object"},
                "messages": [{"role": "system", "content": system + "\nReturn JSON only."},
                             {"role": "user", "content": json.dumps(payload, ensure_ascii=False)}]}
        result = await client.post("chat/completions", json=body)
        if result.status_code == 429 and "insufficient_quota" in result.text:
            raise QuotaExhausted("qwen3.8-flash workspace quota exhausted")
        result.raise_for_status()
        data = result.json()
        for k, v in data.get("usage", {}).items():
            if k in ("prompt_tokens", "completion_tokens"):
                counts[k] += v
        return json.loads(data["choices"][0]["message"]["content"])

    async def compare(batch):
        prompt = make_prompt(prompt_text("original_pair", "compare"), batch, fragments)
        try:
            output = await complete("compare", prompt.system,
                                    {**json.loads(prompt.user), "output_schema": PairReadings.model_json_schema()})
            readings = PairReadings.model_validate(output).readings
            by_id = {r.candidate_id: r for r in readings}
            if len(readings) != len(batch) or len(by_id) != len(batch):
                raise ValueError("incomplete readings")
        except QuotaExhausted:
            raise
        except Exception as exc:
            counts["execution_gaps"] += len(batch)
            counts[type(exc).__name__] += 1
            return
        ids = {k: r["evidence"]["sentence_id"] for k, r in fragments.items()}
        for pair in batch:
            try:
                judgment = reading_judgment(by_id[pair["candidate_id"]], pair, ids)
                if judgment is None:
                    raise ValueError("invalid reading")
                if judgment.verdict not in ("candidate_conflict", "needs_human_review"):
                    continue
                candidate = finding(label, pair, judgment, fragments, docs, docs)
                context = proof_inputs(pair, fragments, {})
                raw = await adjudicate(candidate, context, complete=complete)
                counts[raw["verdict"]] += 1
                if raw["verdict"] == "conflict":
                    sample = gold_match(pair)
                    if sample:
                        checks[sample["id"]]["confirmed"] = True
                        cited = {sid for item in raw.get("proof_obligations", {}).values()
                                 for sid in item.get("sentence_ids", [])}
                        evidence = {side: "".join(row.get("quote", "") for row in context["sentences"]
                                    if row["sentence_id"] in cited and row["sentence_id"] in
                                    context[f"side_{side}_sentence_ids"]) for side in ("a", "b")}
                        verified = all(term in text for text in evidence.values()
                                       for term in sample["matter"] + sample["conditions"])
                        checks[sample["id"]]["verified_evidence"] |= verified
                    if not sample or sample["expected"] != "confirmed":
                        counts["unexpected"] += 1
            except QuotaExhausted:
                raise
            except Exception as exc:
                counts["execution_gaps"] += 1
                counts[type(exc).__name__] += 1
    if live:
        for i in range(0, len(pairs), 4):
            await compare(pairs[i:i + 4])
    return {"corpus": label, "model": os.environ.get("CONFLICT_EVAL_MODEL") if live else None,
            "coverage": ledger["coverage"], "checks": checks, "metrics": dict(counts),
            "elapsed_seconds": round(time.monotonic() - started, 2)}


async def main(args):
    sys.path.insert(0, str(args.reference / "backend"))
    import httpx
    samples = json.loads(GOLD.read_text())["cases"]
    corpora = [] if args.mode == "mixed" else [[s] for s in samples]
    if args.mode != "single":
        corpora.append(samples)
    options = {}
    if args.live:
        model = os.environ.setdefault("CONFLICT_EVAL_MODEL", "qwen3.8-flash")
        if model != "qwen3.8-flash":
            raise ValueError("The comparison model is qwen3.8-flash")
        options["base_url"] = os.environ["CONFLICT_EVAL_BASE_URL"].rstrip("/") + "/"
        options["headers"] = {"Authorization": "Bearer " + os.getenv("CONFLICT_EVAL_API_KEY", "")}
    async with httpx.AsyncClient(timeout=120, **options) as client:
        limit = asyncio.Semaphore(2)
        async def run(corpus):
            async with limit:
                report = await evaluate(corpus, len(corpus) > 1, args.live, args.budget, client)
                print(json.dumps(report, ensure_ascii=False), flush=True)
                return report
        reports = await asyncio.gather(*(run(c) for c in corpora))
        if any(r["metrics"].get("execution_gaps") for r in reports):
            return 1
    return 0


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--reference", type=Path, required=True)
    parser.add_argument("--mode", choices=("single", "mixed", "all"), default="all")
    parser.add_argument("--budget", type=int, default=64)
    parser.add_argument("--live", action="store_true")
    raise SystemExit(asyncio.run(main(parser.parse_args())))
