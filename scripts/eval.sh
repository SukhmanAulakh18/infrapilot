#!/usr/bin/env bash
# Scores a real model on the fix-first triage evaluation set (internal/assistant/eval_test.go).
# It makes model calls: scenarios x EVAL_RUNS (16 x 3 = 48 by default). Nothing is created anywhere.
# It reads only EVAL_* settings, never the ANTHROPIC_* ones your other tools may have set.
#
#   Local and free (Ollama running, model pulled):  scripts/eval.sh
#   Another Ollama model:                            EVAL_MODEL=llama3.1:8b scripts/eval.sh
#   Claude (set the key in your own shell):          EVAL_API_KEY=... EVAL_MODEL=claude-sonnet-5-5 \
#                                                    EVAL_BASE_URL=https://api.anthropic.com scripts/eval.sh
# EVAL_RUNS=5 repeats more; EVAL_TIMEOUT=10m waits longer per call; EVAL_OUT=file writes the scorecard.
set -euo pipefail
cd "$(dirname "$0")/.."
export ANTHROPIC_API_KEY="${EVAL_API_KEY:-ollama}"
export ANTHROPIC_BASE_URL="${EVAL_BASE_URL:-http://127.0.0.1:11434}"
export ASSISTANT_MODEL="${EVAL_MODEL:-qwen2.5:7b}"
echo "scoring $ASSISTANT_MODEL at $ANTHROPIC_BASE_URL"
EVAL_LIVE=1 go test -count=1 -timeout 60m -run TestTriageEvalLive -v ./internal/assistant | awk '/^PASS|^ok/{next} /^(=== |--- )/{next} {print}'
