#!/usr/bin/env bash
# Run a Dockerfile target with BuildKit and copy the result into the tree.
#   hack/dev.sh tidy       go mod tidy  -> go.mod go.sum
#   hack/dev.sh generate   controller-gen -> api/**/zz_generated.deepcopy.go, config/crd, config/rbac
#   hack/dev.sh test       go vet + go test (the build fails if a test fails; log in out/test.log)
#   hack/dev.sh envtest    controllers + CRDs against a real kube-apiserver (setup-envtest, k8s 1.37)
#   hack/dev.sh bin        the static binary -> out/model-operator (to run the subcommands in this pod)
#   hack/dev.sh push <ref> release image pushed to a registry (dev builds: registry.k.johnsonlab.dev/dev/model-operator:<unique tag>)
#   hack/dev.sh image      release image build, no push (CI pushes to ghcr)
set -euo pipefail
cd "$(dirname "$0")/.."
target=${1:?usage: hack/dev.sh tidy|generate|test|envtest|bin|push|image}
rm -rf out && mkdir -p out
case "$target" in
  tidy)     buildctl build --frontend dockerfile.v0 --local context=. --local dockerfile=. --opt target=tidy --output type=local,dest=out && cp out/go.mod out/go.sum . ;;
  generate) buildctl build --frontend dockerfile.v0 --local context=. --local dockerfile=. --opt target=generate --output type=local,dest=out && cp -r out/api/. api/ && mkdir -p config && cp -r out/config/. config/ ;;
  test)     buildctl build --frontend dockerfile.v0 --local context=. --local dockerfile=. --opt target=test --progress=plain 2>&1 | grep -vE '^#[0-9]+ (DONE|CACHED|\[|sha256|resolve|extracting|transferring)' | tail -80 ;;
  envtest)  buildctl build --frontend dockerfile.v0 --local context=. --local dockerfile=. --opt target=envtest --progress=plain 2>&1 | grep -E '^#[0-9]+ [0-9.]+ ' | sed 's/^#[0-9]* [0-9.]* //' | tail -70 ;;
  bin)      buildctl build --frontend dockerfile.v0 --local context=. --local dockerfile=. --opt target=bin --output type=local,dest=out ;;
  push)     ref=${2:?usage: hack/dev.sh push <registry/repo:tag>}; buildctl build --frontend dockerfile.v0 --local context=. --local dockerfile=. --opt target=image --output type=image,name="$ref",push=true ;;
  image)    buildctl build --frontend dockerfile.v0 --local context=. --local dockerfile=. --opt target=image --output type=image,name=model-operator:dev,push=false ;;
  *) echo "unknown target $target" >&2; exit 2 ;;
esac
