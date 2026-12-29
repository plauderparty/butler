#!/bin/sh
# Download and verify the configured GGUF model, remove superseded model files,
# then exec the official llama.cpp server. The model volume is the only
# writable persistent path.
set -eu
umask 022

: "${AI_MODEL_URL:?AI_MODEL_URL is required}"
: "${AI_MODEL_SHA256:?AI_MODEL_SHA256 is required}"
: "${AI_CHAT_CONTEXT_TOKENS:?AI_CHAT_CONTEXT_TOKENS is required}"
MODEL_DIR="${AI_MODEL_DIR:-/models}"

lower_sha=$(printf '%s' "$AI_MODEL_SHA256" | tr 'A-F' 'a-f')
case "$lower_sha" in
  *[!0-9a-f]*|'')
    echo "AI_MODEL_SHA256 must be a 64-character hexadecimal SHA-256 digest" >&2
    exit 1
    ;;
esac
if [ "${#lower_sha}" -ne 64 ]; then
  echo "AI_MODEL_SHA256 must be a 64-character hexadecimal SHA-256 digest" >&2
  exit 1
fi

mkdir -p "$MODEL_DIR"
# Remove incomplete downloads from a previously interrupted start. Verified
# model files are never touched here.
rm -f "$MODEL_DIR"/.download-*.part
MODEL="$MODEL_DIR/model-$lower_sha.gguf"

verify_model() {
  [ -f "$1" ] || return 1
  actual=$(sha256sum "$1" | awk '{print $1}')
  [ "$actual" = "$lower_sha" ]
}

if ! verify_model "$MODEL"; then
  tmp="$MODEL_DIR/.download-$lower_sha.$$.part"
  trap 'rm -f "$tmp"' EXIT HUP INT TERM
  echo "Downloading verified model into $MODEL" >&2
  curl -fL --retry 3 --retry-delay 2 --retry-all-errors \
    --connect-timeout 20 --output "$tmp" "$AI_MODEL_URL"
  if ! verify_model "$tmp"; then
    echo "Downloaded model checksum does not match AI_MODEL_SHA256" >&2
    exit 1
  fi
  mv -f "$tmp" "$MODEL"
  trap - EXIT HUP INT TERM
fi

# The replacement is verified. Only now remove older model files and partial
# downloads so a failed download never destroys the previous cache.
for candidate in "$MODEL_DIR"/model-*.gguf; do
  [ -e "$candidate" ] || continue
  [ "$candidate" = "$MODEL" ] || rm -f -- "$candidate"
done
for candidate in "$MODEL_DIR"/.download-*.part; do
  [ -e "$candidate" ] || continue
  rm -f -- "$candidate"
done

# Butler serializes inference itself, so one slot lets every queued request
# reuse the same cached prompt prefix. Butler enforces a byte-level prompt
# budget against the same AI_CHAT_CONTEXT_TOKENS value passed by Compose.
CTX_SIZE="$AI_CHAT_CONTEXT_TOKENS"
case "$CTX_SIZE" in
  *[!0-9]*|'') echo "AI_CHAT_CONTEXT_TOKENS must be a positive integer" >&2; exit 1 ;;
esac
[ "$CTX_SIZE" -ge 512 ] || { echo "AI_CHAT_CONTEXT_TOKENS must be at least 512" >&2; exit 1; }
[ "$CTX_SIZE" -le 32768 ] || { echo "AI_CHAT_CONTEXT_TOKENS must not exceed 32768" >&2; exit 1; }

exec /app/llama-server \
  --model "$MODEL" \
  --host 0.0.0.0 \
  --port 8080 \
  --threads 2 \
  --threads-batch 2 \
  --parallel 1 \
  --ctx-size "$CTX_SIZE" \
  --batch-size 512 \
  --ubatch-size 512 \
  --cache-reuse 256 \
  --reasoning-budget 0 \
  --jinja \
  --no-webui \
  --no-warmup
