# model-operator

A Kubernetes controller and two CRDs (`Hardware`, `Model`, group `models.johnsonlab.dev/v1alpha1`) that serve LLMs on the
johnsonlab cluster: it downloads and verifies the weights, runs the engine, tracks status, and publishes everything
harnesses care about (context, slots, modalities, readiness) in `status`. LiteLLM, take-a-number and the OpenCode config
read the CRs from the Kubernetes API and apply them to themselves (small watchers in this repo).

Design and decisions: `docs/model-operator.md` in [cluster-gitops](https://github.com/chrisjohnson/cluster-gitops) (draft, PR 42).

Status: **early scaffold.** API types, CRDs and the engine adapters exist; the controllers are being written.

## Develop

There is no Go toolchain in the agent pod, so everything runs in BuildKit (`buildctl`): `hack/dev.sh tidy|generate|test|image`.
With a local Go toolchain, `go test ./...` and `controller-gen` (v0.23.0, see the Dockerfile) work the usual way.
