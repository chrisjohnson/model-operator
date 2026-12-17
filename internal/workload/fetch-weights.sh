#!/bin/sh
# Make /weights match weights.txt: verify what is there, download what is missing (resumable), and never leave an
# unverified file under its final name. Idempotent: a verified file has a `<file>.sha256` marker and is not re-read.
#   MODE=fetch  (the Job) download and verify
#   MODE=check  (the server's init container) only confirm every file is present with a matching marker
# In fetch mode a top-level file that weights.txt no longer lists (with its .sha256 marker or .partial) is deleted, so
# dropping a line frees its disk (PRUNE=0 downloads only: the controller prunes after the server has switched to the new files). Nothing else writes this volume.
set -eu
LIST="${LIST:-/config/weights.txt}" DIR=/weights MODE="${MODE:-fetch}"
missing=0
if [ "$MODE" = fetch ]; then
  # One writer at a time. When Argo replaces this Job, the old pod can still be appending during its grace period while
  # the new one resumes the same file (it happened: 5 MB interleaved, 2026-12-13). The lock is the volume's, so it holds
  # across pods on the node, and the kernel drops it when its holder dies.
  exec 9>"$DIR/.fetch.lock"
  flock -n 9 || { echo "waiting for another fetcher to finish"; flock 9; }
fi
while read -r repo rev path sha size; do
  case "$repo" in ''|'#'*) continue ;; esac
  dest="$DIR/$path" part="$DIR/$path.partial" marker="$DIR/$path.sha256"
  if [ -f "$dest" ] && [ "$(cat "$marker" 2>/dev/null)" = "$sha" ] && [ "$(stat -c %s "$dest")" = "$size" ]; then
    echo "ok       $path"; continue
  fi
  if [ "$MODE" = check ]; then echo "MISSING  $path (run the fetch-weights Job)"; missing=1; continue; fi
  mkdir -p "$(dirname "$dest")"
  rm -f "$marker"
  [ -f "$dest" ] && mv "$dest" "$part"          # present but unverified: verify it again as a partial
  have=$(stat -c %s "$part" 2>/dev/null || echo 0)
  if [ "$have" -gt "$size" ]; then rm -f "$part"; echo "FAIL     $path: partial is $have bytes, larger than $size: corrupt, deleted" >&2; exit 1; fi
  free=$(df -Pk "$DIR" | awk 'NR==2 {print $4 * 1024}')
  if [ $((size - have)) -gt "$free" ]; then echo "FAIL     $path: needs $((size - have)) more bytes, $free free" >&2; exit 1; fi
  if [ "$have" -lt "$size" ]; then
    echo "fetch    $path ($have of $size bytes present) from $repo@$rev"
    ( while sleep 60; do echo "         $(( $(stat -c %s "$part" 2>/dev/null || echo 0) / 1048576 )) of $((size / 1048576)) MiB"; done ) &
    progress=$!
    curl -fsSL --retry 20 --retry-all-errors --retry-delay 15 --speed-limit 1048576 --speed-time 120 \
      -A cluster-gitops-fetch-weights -C - -o "$part" "https://huggingface.co/$repo/resolve/$rev/$path" || { kill $progress; exit 1; }
    kill $progress
  fi
  [ "$(stat -c %s "$part")" = "$size" ] || { echo "FAIL     $path: size $(stat -c %s "$part") != $size; resuming next try" >&2; exit 1; }
  echo "verify   $path"
  got=$(sha256sum "$part" | cut -d' ' -f1)
  if [ "$got" != "$sha" ]; then rm -f "$part"; echo "FAIL     $path: sha256 $got != $sha (deleted)" >&2; exit 1; fi
  mv "$part" "$dest" && echo "$sha" > "$marker"
  echo "ok       $path (downloaded)"
done < "$LIST"
if [ "$MODE" = fetch ] && [ "${PRUNE:-1}" = 1 ]; then
  listed=$(awk '$1 !~ /^#/ && NF >= 3 {print $3}' "$LIST")
  [ -n "$listed" ] || { echo "FAIL     weights.txt lists nothing: not pruning" >&2; exit 1; }
  for f in "$DIR"/*; do
    [ -f "$f" ] || continue
    base=$(basename "$f"); base=${base%.sha256}; base=${base%.partial}
    echo "$listed" | grep -qxF "$base" || { echo "prune    $(basename "$f") (not in weights.txt)"; rm -f "$f"; }
  done
fi
exit "$missing"
