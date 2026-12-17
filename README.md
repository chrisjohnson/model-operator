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

## Consumers (all read the CRs from the Kubernetes API, read-only; each is a subcommand of the same image)
- `tan-sync`: builds one take-a-number queue per hardware (limit = `Hardware.spec.queue.limit` or the sum of its running
  models' slots; models = public ids and aliases) and POSTs it to `/api/set-limits` every resync. set-limits **removes any queue it
  is not given**, so queues the catalog does not manage are re-sent as they are (`--drop-unmanaged` to remove them).
- `litellm-sync`: creates, updates and deletes LiteLLM rows (`model_info.managed_by = model-operator`; one row per public id and alias).
  A model is registered when it first becomes ready and keeps its row through restarts; Stopped or deleted removes it. Rows it does
  not own are never touched unless named in `--adopt` (how a legacy role such as `medium-dense` is taken over). It does nothing when
  the catalog is empty. The create and delete calls (`POST /model/new`, `POST /model/delete`) are from the docs, not yet exercised
  against this cluster's LiteLLM; the update call is the one this cluster already uses.
- `render-opencode`: `kubectl get hardware,models -n models -o json | model-operator render-opencode --output extra.json`, for
  `OPENCODE_CONFIG` (merges over the global config; checked on OpenCode 1.18.34, where a provider per hardware and a model id
  of `<hardware>/<name>` load with their limits and capabilities).

## How a Model is reconciled
1. Resolve `spec.hardware` to a `Hardware` (node + device) or, failing that, a Node name (CPU-only model).
2. Make sure the volume exists (`storage.existingClaim`, or a claim the controller creates and never deletes).
3. Download: one Job per target set (`<model>-fetch-<hash>`), running `fetch-weights.sh` (resumable, sha256-verified, one
   writer). A shifted target is a new set; the old entry stays in status as `retired`.
4. Only when the new set is verified, create or update the Deployment (`Recreate`, hardened, init check refuses unverified
   files). Until then a running server keeps its old files and config; its status stays `Ready`.
5. When the server runs on the new set, a prune Job deletes files no target lists, and stale ConfigMaps/Jobs are removed.
6. `status` carries what consumers need: `publicId`, `servedModelName`, `endpoint`, `ready`, `effective`, per-artifact state.

## Develop

There is no Go toolchain in the agent pod, so everything runs in BuildKit (`buildctl`): `hack/dev.sh tidy|generate|test|image`.
With a local Go toolchain, `go test ./...` and `controller-gen` (v0.23.0, see the Dockerfile) work the usual way.
