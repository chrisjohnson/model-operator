# syntax=docker/dockerfile:1
# Everything (tidy, code generation, tests, the release image) runs in BuildKit: there is no Go toolchain in the agent pod.
# hack/dev.sh <target> wraps `buildctl`. Targets: tidy, generate, test, image.
FROM golang:1.27.5-bookworm@sha256:d4287285014a0f2664e06158c254c19ac707abbdc2120e66cf6a5b6b6d29ed8f AS base
ENV CGO_ENABLED=0 GOFLAGS=-mod=mod
WORKDIR /src
COPY go.mod go.sum* ./
RUN --mount=type=cache,target=/go/pkg/mod go mod download

FROM base AS tools
RUN --mount=type=cache,target=/go/pkg/mod go install sigs.k8s.io/controller-tools/cmd/controller-gen@v0.23.0

# --- tidy: writes go.mod and go.sum back
FROM base AS tidy-run
COPY . .
RUN --mount=type=cache,target=/go/pkg/mod go mod tidy
FROM scratch AS tidy
COPY --from=tidy-run /src/go.mod /src/go.sum /

# --- generate: deepcopy, CRDs and RBAC
FROM tools AS generate-run
COPY . .
RUN --mount=type=cache,target=/go/pkg/mod controller-gen object paths=./api/... \
 && controller-gen crd paths=./api/... output:crd:dir=config/crd \
 && controller-gen rbac:roleName=model-operator paths=./internal/... output:rbac:dir=config/rbac
FROM scratch AS generate
COPY --from=generate-run /src/api /api
COPY --from=generate-run /src/config /config

# --- test: vet and unit tests (fails the build on a failure)
FROM base AS test
COPY . .
RUN --mount=type=cache,target=/go/pkg/mod --mount=type=cache,target=/root/.cache/go-build go vet ./... && go test ./... 2>&1 | tee /test.log

# --- envtest: the controllers and the CRDs (CEL rules included) against a real kube-apiserver and etcd, same minor as the cluster
FROM base AS envtest
RUN --mount=type=cache,target=/go/pkg/mod go install sigs.k8s.io/controller-runtime/tools/setup-envtest@release-0.25 \
 && setup-envtest use 1.37.0 --bin-dir /envtest -p path > /envtest.path
COPY . .
RUN --mount=type=cache,target=/go/pkg/mod --mount=type=cache,target=/root/.cache/go-build \
    KUBEBUILDER_ASSETS=$(cat /envtest.path) go test -tags envtest -count=1 -v ./internal/controller/ 2>&1 | tee /envtest.log | grep -E '^(---|===|ok|FAIL|PASS|panic)|_test.go' | grep -v '=== RUN' | tail -60

# --- release image
FROM base AS build
COPY . .
RUN --mount=type=cache,target=/go/pkg/mod --mount=type=cache,target=/root/.cache/go-build \
    go build -trimpath -ldflags='-s -w' -o /model-operator ./cmd/model-operator
FROM scratch AS bin
COPY --from=build /model-operator /model-operator

FROM gcr.io/distroless/static:nonroot AS image
COPY --from=build /model-operator /model-operator
USER 65532:65532
ENTRYPOINT ["/model-operator"]
