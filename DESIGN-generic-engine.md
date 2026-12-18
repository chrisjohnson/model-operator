# Design: bake the engine into the Model (drop the compiled engine registry)

Status: **proposal** — not implemented. Branch `feat/generic-engine-in-model`.
Author: t3code agent, 2026-12-18.

## Why

The `Model` CRD today selects a compiled engine adapter by name (`spec.runtime.engine: radiance|fake`) and the adapter
(`internal/engine/*.go`) turns `spec.serving` + `spec.runtime.config` into the container's command, args, env, config
files and probe paths. Adding an engine means writing Go, rebuilding the operator image, and rolling the controller.

That does not match how engines actually behave here. The `strix-halo-r9700-llm-builds` catalog has **195 builds but the
"engine" is not a reusable unit** — it is usually one model on one piece of hardware with one set of flags:

- `halogen-flash-server-v1` (20 builds) is **exclusively** Qwen3.8-Flash-Next on the Strix APU; the upstream repo is
  literally `peonist-ai/halogen-qwen3.8-flash-next`. There is no "halogen engine" apart from this model.
- `radiance-hip-v1` (30 builds) is all Qwen3.8-27B FP8 / Swift-1.5 on the R9700 — one model family, one card, one quant.
- `llamacpp-vulkan-radv-v1` (53 builds) spans 30 different model/quant pairs — the one case where the engine *is*
  reusable across GGUFs (mainline llama.cpp), and even it forks per ROCm/Vulkan version
  (`llamacpp-rocm100-lazy-direct-v1`, `llamacpp-rocm714-mtp-v1`, `llamacpp-laguna-fork-rocm-7.2.2-v1`).

So an "Engine" object would either be a thin, mostly-empty shell (every Model overrides everything anyway) or a
model-and-hardware-specific thing that should not be called an engine at all. A separate Engine CRD also forces generic
names (`radiance`) that collide: radiance-for-qwen4-on-R9700 is not radiance-for-something-else-on-the-same-card.

**Decision: the engine is data in the Model, not code in the operator.** A Model CR *is* a build: weights + image +
the exact launch configuration. The operator renders it generically; adding or changing an engine is a CR edit in git,
never a Go change.

## What an engine adapter does today (and why it is declarable)

`Engine.Render(m) -> Output` where `Output` is:

| field | radiance | halogen (target) |
|---|---|---|
| `Files` (ConfigMap at `/config`) | one `radiance.yaml` | none (env-driven) |
| `Command` | image entrypoint | `[/usr/local/bin/entrypoint.sh, all]` |
| `Args` | `--config /config/radiance.yaml` | none |
| `Env` | `GPU_MAX_ALLOC_PERCENT=100`, `GPU_MAX_HEAP_SIZE=100` | ~15 `HALOGEN_*` vars |
| `HealthPath` / `MetricsPath` | `/health`, `/metrics` | `/health`, `/metrics` |

That is "a list of params and a docker image," plus one translation: `spec.serving` (the harness-facing contract) must
be mapped onto each engine's own knob names. Everything else is already Kubernetes primitives (ConfigMap, env, args).

## The new `spec.runtime`

`spec.runtime` gains the fields an engine needs to launch, and loses the engine registry:

```yaml
spec:
  runtime:
    # REMOVED: engine (the compiled-adapter selector)

    image: ghcr.io/peonist-ai/halogen-flash-server:0.20.5@sha256:...   # unchanged: pinned by digest

    # NEW: how to launch the container. Command/Args default to the image's own entrypoint when omitted.
    command: ["/usr/local/bin/entrypoint.sh", "all"]
    args: []

    # NEW: env the engine needs. Static values; the serving-derived ones can use {{...}} placeholders inline,
    # or be set via servingMap.env below (convenience for flat-env engines).
    env:
      HALOGEN_BIND: "0.0.0.0"
      HALOGEN_API_PORT: "8080"          # must equal the operator's fixed Port (network policy + Service rely on it)
      HALOGEN_ROPE_YARN: "2"
      HALOGEN_KV8: "1"
      HALOGEN_WEIGHTS_LOCK: "1"
      HALOGEN_KV_POOL_POSITIONS: "1048576"
      # the checkpoint / sidecar paths, referencing the mounted artifacts (see "artifacts and mounts")
      HALOGEN_CHECKPOINT: /models/qwen38-flash-next-v2.hgn
      HALOGEN_VISION_TOWER: /models/qwen38-flash-next-vision.hgn
      HALOGEN_TOKENIZER: /models/tokenizer

    # CHANGED: config is now an arbitrary set of files rendered into the ConfigMap (was: one YAML tree for radiance).
    # Keyed by filename. Each value is a template: {{...}} placeholders are resolved by the renderer, so the
    # serving-derived keys (context length, slots, the model path) are written inline where the engine expects them.
    # Radiance puts its one radiance.yaml here; halogen has none (env-driven).
    configFiles:
      radiance.yaml: |
        server:
          host: 0.0.0.0
          port: {{ .Port }}
        memory:
          gpu-headroom-mib: 768
          host-headroom-mib: 2048
        models:
          qwen4-35b-a3b:
            model: {{ .ModelFile }}
            tp: 1
            max-model-len: {{ .Serving.ContextTokens }}
            max-num-seqs: {{ .Serving.MaxConcurrentSlots }}
            ...

    # NEW: convenience for engines that take the serving values as flat env vars. The same {{...}} placeholders work
    # inline in command/args/env/configFiles; this is just the ergonomic form for halogen-style env config.
    servingMap:
      env:
        HALOGEN_CTX: "{{ .Serving.ContextTokens }}"
        HALOGEN_KV_SLOTS: "{{ .Serving.MaxConcurrentSlots }}"
        HALOGEN_MAX_TOK: "{{ .Serving.MaxOutputTokens }}"

    # NEW: probe paths (were hardcoded per adapter). Default /health and /metrics.
    healthPath: /health
    metricsPath: /metrics

    # unchanged: servedModelName, modelArtifact, resources, runtimeClassName, startupTimeoutSeconds
```

### placeholders

`{{...}}` is resolved by the controller against a small context, **inline in `command`, `args`, `env` values and
`configFiles`** (and in `servingMap.env`):

- `.Serving.ContextTokens`, `.Serving.MaxOutputTokens`, `.Serving.MaxConcurrentSlots` — from `spec.serving`.
- `.Port` — the operator's fixed engine port (8080).
- `.ModelFile` — the in-container path of the main artifact (`.ModelArtifact` or the first), i.e. `/models/<file>`.
- `.ServedName` — `spec.runtime.servedModelName` or `<hardware>-<name>`.

This is why there is no separate "servingMap.config" dotted-path mechanism: radiance's config keys contain dots
(`models.qwen4-35b-a3b.max-model-len`), so a dotted-path address is ambiguous. Inline placeholders put the serving
value exactly where the engine expects it, in the file's own structure, with no path syntax to get wrong. A template
that references an unknown field is a reconcile error (loud, not silent), same discipline as the radiance adapter's
"refuse to start" `ngram-placement: ram`.

### artifacts and mounts

Unchanged from today: the weights claim is mounted read-only at `/models` (`engine.ModelsDir`), every artifact lands
there by its `name`/path, and the init container verifies sha256 before the engine starts. The engine's `env`/`config`
reference those paths directly (`/models/qwen38-flash-next-v2.hgn`, `/models/tokenizer`, ...). For halogen's sidecars
(vision, mtp, tokenizer) the Model simply lists them as artifacts and points the env at their mounted paths — no new
volume machinery, because they all live on the same claim. (If a future engine needs a *second* volume, that is a
follow-up; today one claim covers every file an engine reads.)

## What the operator does instead of `engine.For(name).Render(m)`

A single generic renderer replaces the registry:

1. Resolve placeholders in `env`, `args`, `command` against the serving/artifact context.
2. Render `configFiles` (substitute `servingMap.config` paths into the named files).
3. Build `Output{Files, Command, Args, Env, HealthPath, MetricsPath}` exactly as the adapters do today.
4. Hand it to the existing `workload.Deployment(...)` builder — **unchanged**. The Deployment/Service/fetch/Job builders
   already consume `Output`; only the thing that *produces* `Output` changes.

So the blast radius is: delete `internal/engine/{radiance,fake}.go` and the `For` switch, add
`internal/engine/render.go` (the generic renderer), and move the `Engine`/`Output` types if useful. The controller's
reconcile loop, the workload builders, the consumers (litellm/tan/opencode), the CRD's serving/storage/artifacts/status
— all untouched.

## radiance compatibility (the hard constraint)

**I am running on `mana-vault-default` right now.** If this change breaks the operator's reconciliation of that live
Model, the model I am served by goes down and this task dies mid-flight. So:

1. **The migration parity test is the contract.** `internal/engine/migration_test.go` renders `mana-vault-default.yaml`
   and diffs it against `qwen4-radiance.yaml` (the live ConfigMap). After the refactor, the *generic renderer* must
   produce byte-identical output for a radiance-style Model. The test is rewritten to call the generic renderer instead
   of `Radiance{}.Render`, but the assertion (rendered == live) is unchanged. **This test passing is the gate.**
2. **Staged migration, never both-at-once.** The CRD change is additive-first:
   - Phase A: add the new `runtime` fields (`command`, `args`, `env`, `configFiles`, `servingMap`, `healthPath`,
     `metricsPath`) as optional; keep `engine` + the compiled adapters working. Deploy. Verify mana-vault still reconciles
     (it still uses `engine: radiance`).
   - Phase B: express mana-vault as a generic (data) Model in a test, prove the generic renderer reproduces the live
     radiance config (parity test). Do NOT apply it to the live Model yet.
   - Phase C: switch the live `mana-vault-default` CR to the generic form in a single PR, watch it reconcile and stay
     Ready. Roll back by reverting the PR if anything drifts.
   - Phase D: delete the compiled adapters and the `engine` field.
   Each phase is a separate commit/PR; an interruption between phases leaves a working cluster.
3. **The `fake` engine stays** (it is the test harness's stub, not a real engine) — reimplemented as a generic Model in
   the envtest fixtures, or kept as a tiny built-in for rehearsals. Either way it is not a "registry" entry anymore.

## QFN / halogen falls out as pure data

With the above, the QFN Model is a CR with no Go: `image` = halogen 0.20.5 by digest, `command` = entrypoint.sh all,
`env` = the `HALOGEN_*` set from the benchmark (CTX 524288, YARN 2, KV8, WEIGHTS_LOCK, KV_POOL_POSITIONS 1048576,
KV_SLOTS via servingMap), `servingMap.env` mapping contextTokens/slots/maxOutputTokens, `storage` = local-path-retain
~130Gi, `artifacts` = v2.hgn + ngram + vision + mtp + tokenizer (peonist-ai/halogen-qwen3.8-flash-next @ e3a456b5...,
sha256s already collected), `state: Stopped`, Hardware pointing at the future node so the fetch Job stays Pending.
Staged with no download, exactly as designed earlier.

## Tradeoffs accepted

- **No compiled validation.** The operator cannot reject a nonsense halogen config; a crashloop is the feedback. For a
  catalog of one-off experimental builds this is the right trade (the build *is* the experiment), and the placeholder
  resolver still errors loudly on unknown fields.
- **servingMap is a mini-language.** It covers flat env (halogen) and dotted YAML paths (radiance). An engine whose
  launch surface is neither (e.g. a JSON config with computed values) might need a hook — none in the current catalog
  does; revisit if one appears.
- **Verbosity.** A generic Model repeats more than `engine: radiance` + a config tree. That repetition is the point:
  each build is explicit and self-contained, matching the builds repo's one-dir-per-build model.

## Out of scope (follow-ups)

- A second volume / per-artifact mount paths (today one claim at `/models` covers everything).
- Engine "templates" or defaults to cut verbosity for the reusable-engines case (mainline llama.cpp across many GGUFs) —
  only worth it if that case grows; today it is the minority.
- Download-progress and the cluster-gitops `apps/models` app (already noted as not-yet in the README).
