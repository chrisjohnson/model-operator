# model-operator

A Kubernetes controller and two CRDs (`Hardware`, `Model`, group `models.johnsonlab.dev/v1alpha1`) that serve LLMs on the
johnsonlab cluster: it downloads and verifies the weights, runs the engine, tracks status, and publishes everything
harnesses care about (context, slots, modalities, readiness) in `status`. LiteLLM, take-a-number and the OpenCode config
read the CRs from the Kubernetes API and apply them to themselves (small watchers in this repo).

Design and decisions: `docs/model-operator.md` in [cluster-gitops](https://github.com/chrisjohnson/cluster-gitops) (draft, PR 42).

Status: **phase 1 core, not deployed.** Implemented and unit-tested: the `Hardware` and `Model` CRDs (CEL-validated), the
radiance and fake engine adapters, the workload builders (Deployment, Service, config, fetch/prune Jobs) and both
reconcilers (placement, verified downloads, rollout that waits for verified files, retired-target pruning, status).
Also implemented and unit-tested: the three pull consumers (below). Not yet: download progress; the cluster-gitops app
(`apps/models`); envtest / a cluster rehearsal (the CEL rules in the CRDs have never run against a real API server).

## Consumers (all read the CRs from the Kubernetes API, read-only; each is a subcommand of the same image; `render-dsh` reads a
template plus the same `kubectl` JSON on stdin)
- `tan-sync`: builds one take-a-number queue per hardware (limit = `Hardware.spec.queue.limit` or the sum of its running
  models' slots; models = public ids and aliases) and POSTs it to `/api/set-limits` every resync. set-limits **removes any queue it
  is not given**, so queues the catalog does not manage are removed, except those named in `--keep` (hardware not on the operator yet).
  `--router <id>` (repeatable) also publishes router aliases in the same payload: each gets `policy {"type":"alternate",
  "ttlMinutes": <n>}` over the public ids of every running model (the same set that gets queue entries, no aliases), and the
  `routers` key is omitted when no `--router` is given or fewer than 2 models are running, so the daemon keeps whatever
  routers it had. `--router-ttl-minutes <n>` (default 30) sets the policy TTL.
- `litellm-sync`: creates, updates and deletes LiteLLM rows (`model_info.managed_by = model-operator`; one row per public id and alias).
  A model is registered when it first becomes ready and keeps its row through restarts; Stopped or deleted removes it. Rows it does
  not own are never touched unless named in `--adopt` (how a legacy role such as `medium-dense` is taken over) or `--retire` (deleted
  when no model wants the name: how a role whose hardware has left the cluster, such as `big-moe`, is removed; idempotent, drop the flag afterwards). It does nothing when
  the catalog is empty. The create and delete calls (`POST /model/new`, `POST /model/delete`) are from the docs, not yet exercised
  against this cluster's LiteLLM; the update call is the one this cluster already uses.
- `render-opencode`: `kubectl get hardware,models -n models -o json | model-operator render-opencode --output extra.json`, for
  `OPENCODE_CONFIG` (merges over the global config; checked on OpenCode 1.18.34, where a provider per hardware and a model id
  of `<hardware>/<name>` load with their limits and capabilities). With `--watch --output FILE` it keeps running (reads the API like the
   other watchers, re-renders on any change and every `--resync`, rewrites FILE atomically only when the content changes): the T3 pod's
   `opencode-render` sidecar uses it, with `--base-config` carrying over what the catalog does not manage.
- `render-dsh`: writes dsh's settings file (`cordis.patch.yml`) from a template whose catalog-derived blocks sit between
  `# >>> render-dsh <block>` marker pairs (blocks: `providers`, `kanban-providers`, `queues`, `allowed-models`); same input
  (`kubectl get hardware,models -n models -o json` on stdin or `--input`) and `--watch` as `render-opencode`. `--blocks`
  (comma-separated) renders only the named blocks and requires exactly those marker pairs in the template: for a second
  template, dsh's ACP profile settings, which has no kanban and so no `kanban-providers` block, pass
  `--blocks providers,queues,allowed-models`; a template carrying a block outside the list (or one that lacks a listed
  block) is an error.

## Rehearsed in a sandbox (2026-12-17, `dev-modeltest`, deleted afterwards)
A throwaway LiteLLM 1.113.5 + Postgres, take-a-number 0.9.2 (daemon and proxy) and the fake engine, with the two watchers reading a
catalog from a file. Verified for real: `POST /model/new`, `PATCH /model/{id}/update`, `POST /model/delete`; a `/` in a model name through
LiteLLM and through the take-a-number proxy; adopt (a legacy row keeps its id and is repointed), conflict (an unowned row is untouched),
alias removal, restart tolerance (rows stay while not ready), and Stopped (managed rows go); `tan-sync` keeps queues it does not manage across a
take-a-number restart. Two bugs it found, both fixed here: `/api/status` lists `queues` (not `providers`), and a client that closes a connection
with unread data crashes the take-a-number daemon (take-a-number PR 9 fixes the daemon; this client drains and sends `Connection: close`).

## How a Model is reconciled
1. Resolve `spec.hardware` to a `Hardware` (node + device) or, failing that, a Node name (CPU-only model).
2. Make sure the volume exists (`storage.existingClaim`, or a claim the controller creates and never deletes).
3. Download: one Job per target set (`<model>-fetch-<hash>`), running `fetch-weights.sh` (resumable, sha256-verified, one
   writer). A shifted target is a new set; the old entry stays in status as `retired`.
4. Only when the new set is verified, create or update the Deployment (`Recreate`, hardened, init check refuses unverified
   files). Until then a running server keeps its old files and config; its status stays `Ready`.
5. When the server runs on the new set, a prune Job deletes files no target lists, and stale ConfigMaps/Jobs are removed.
6. `status` carries what consumers need: `publicId`, `servedModelName`, `endpoint`, `ready`, `effective`, per-artifact state.
7. `spec.info` (`name`, `parameters`, `quantization`) is descriptive only: nothing is derived from it. `kubectl get models` shows it next to the context length (`Model`, `Params`, `Quant`, `Context`); `-o wide` adds state, the context the running pod has (`Running Ctx`), slots, max output, input modalities, the weights repository and the engine.

## Develop

There is no Go toolchain in the agent pod, so everything runs in BuildKit (`buildctl`): `hack/dev.sh tidy|generate|test|image`.
With a local Go toolchain, `go test ./...` and `controller-gen` (v0.23.0, see the Dockerfile) work the usual way.
