# model-operator

A Kubernetes controller and two CRDs (`Hardware`, `Model`, group `models.johnsonlab.dev/v1alpha1`) that serve LLMs on the
johnsonlab cluster: it downloads and verifies the weights, runs the engine, tracks status, and publishes everything
harnesses care about (context, slots, modalities, readiness) in `status`. LiteLLM, take-a-number and the OpenCode config
read the CRs from the Kubernetes API and apply them to themselves (small watchers in this repo).

Design and decisions: `docs/model-operator.md` in [cluster-gitops](https://github.com/chrisjohnson/cluster-gitops) (draft, PR 42).

Status: **phase 1 core, not deployed.** Implemented and unit-tested: the `Hardware` and `Model` CRDs (CEL-validated), the
radiance and fake engine adapters, the workload builders (Deployment, Service, config, fetch/prune Jobs) and both
reconcilers (placement, verified downloads, rollout that waits for verified files, retired-target pruning, status).
Not yet: the watchers for LiteLLM, take-a-number and OpenCode; download progress; the cluster-gitops app; envtest/cluster rehearsal.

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
