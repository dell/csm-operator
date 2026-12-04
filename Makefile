# Copyright © 2026 Dell Inc. or its subsidiaries. All Rights Reserved.
#
# Dell Technologies, Dell and other trademarks are trademarks of Dell Inc.
# or its subsidiaries. Other trademarks may be trademarks of their respective
# owners.

include images.mk

# Defaults for channels used in the bundle
CHANNELS        ?= stable
DEFAULT_CHANNEL ?= stable

# CHANNELS define the bundle channels used in the bundle.
# Add a new line here if you would like to change its default config. (E.g CHANNELS = "candidate,fast,stable")
# To re-generate a bundle for other specific channels without changing the standard setup, you can:
# - use the CHANNELS as arg of the bundle target (e.g make bundle CHANNELS=candidate,fast,stable)
# - use environment variables to overwrite this value (e.g export CHANNELS="candidate,fast,stable")
ifneq ($(origin CHANNELS), undefined)
BUNDLE_CHANNELS := --channels=$(CHANNELS)
endif

# DEFAULT_CHANNEL defines the default channel used in the bundle.
# Add a new line here if you would like to change its default config. (E.g DEFAULT_CHANNEL = "stable")
# To re-generate a bundle for any other default channel without changing the default setup, you can:
# - use the DEFAULT_CHANNEL as arg of the bundle target (e.g make bundle DEFAULT_CHANNEL=stable)
# - use environment variables to overwrite this value (e.g export DEFAULT_CHANNEL="stable")
ifneq ($(origin DEFAULT_CHANNEL), undefined)
BUNDLE_DEFAULT_CHANNEL := --default-channel=$(DEFAULT_CHANNEL)
endif

# OpenShift versions supported by this operator. Open ended, supports from v4.14 onwards.
OPENSHIFT_VERSIONS ?= v4.14

BUNDLE_METADATA_OPTS ?= $(BUNDLE_CHANNELS) $(BUNDLE_DEFAULT_CHANNEL)


# ENVTEST_K8S_VERSION refers to the version of kubebuilder assets to be downloaded by envtest binary.
ENVTEST_K8S_VERSION = 1.37

# Get the currently used golang install path (in GOPATH/bin, unless GOBIN is set)
ifeq (,$(shell go env GOBIN))
GOBIN=$(shell go env GOPATH)/bin
else
GOBIN=$(shell go env GOBIN)
endif

# Setting SHELL to bash allows bash commands to be executed by recipes.
# This is a requirement for 'setup-envtest.sh' in the test target.
# Options are set to exit when a recipe line exits non-zero or a piped command fails.
SHELL = /usr/bin/env bash -o pipefail
.SHELLFLAGS = -ec

all: build

##@ General

# The help target prints out all targets with their descriptions organized
# beneath their categories. The categories are represented by '##@' and the
# target descriptions by '##'. The awk commands is responsible for reading the
# entire set of makefiles included in this invocation, looking for lines of the
# file as xyz: ## something, and then pretty-format the target and help. Then,
# if there's a line with ##@ something, that gets pretty-printed as a category.
# More info on the usage of ANSI control characters for terminal formatting:
# https://en.wikipedia.org/wiki/ANSI_escape_code#SGR_parameters
# More info on the awk command:
# http://linuxcommand.org/lc3_adv_awk.php

help: ## Display this help.
	@awk 'BEGIN {FS = ":.*##"; printf "\nUsage:\n  make \033[36m<target>\033[0m\n"} /^[a-zA-Z_0-9-]+:.*?##/ { printf "  \033[36m%-15s\033[0m %s\n", $$1, $$2 } /^##@/ { printf "\n\033[1m%s\033[0m\n", substr($$0, 5) } ' $(MAKEFILE_LIST)

##@ Development

clean:
	rm -rf vendor csm-temp-repo csm-common.mk
	go clean -cache

manifests: controller-gen ## Generate WebhookConfiguration, ClusterRole and CustomResourceDefinition objects.
	$(CONTROLLER_GEN) rbac:roleName=manager-role crd webhook paths="./..." output:crd:artifacts:config=config/crd/bases

generate: controller-gen ## Generate code containing DeepCopy, DeepCopyInto, and DeepCopyObject method implementations.
	$(CONTROLLER_GEN) object:headerFile="hack/boilerplate.go.txt" paths="./..."

fmt: ## Run go fmt against code.
	go fmt ./...

vet: ## Run go vet against code.
	go vet ./...

test: manifests gen-semver fmt vet envtest ## Run tests.
	KUBEBUILDER_ASSETS="$(shell $(ENVTEST) use $(ENVTEST_K8S_VERSION) -p path)" go test ./... -coverprofile cover.out

unit-test: ## Run all unit tests as they are done in the GitHub action
	@bash -c 'eval "$$(cd ../.. && tools/get-project-ci-params.sh csm-operator)"; GITHUB_OUTPUT=/dev/null ../../.github/actions/go-code-tester/entrypoint.sh "$$CODE_COVERAGE_TARGET" "." "$$SKIP_LIST" "true" "$$SKIP_TEST" "$$RUN_TEST" "$$EXCLUDE_DIRECTORIES"'

controller-unit-test:
	go clean -cache && go test -v -coverprofile=c.out github.com/dell/csm-operator/controllers

driver-unit-test:
	go clean -cache && go test -v -coverprofile=c.out github.com/dell/csm-operator/pkg/drivers

module-unit-test:
	go clean -cache && go test -v -coverprofile=c.out github.com/dell/csm-operator/pkg/modules

operatorutils-unit-test:
	go clean -cache && go test -v -coverprofile=c.out github.com/dell/csm-operator/pkg/operatorutils

##@ Build

# This will be overridden during image build.
IMAGE_VERSION ?= 0.0.0
LDFLAGS = "-X main.ManifestSemver=$(IMAGE_VERSION)"

tidy:
	GOPRIVATE=github.com go mod tidy
	GOPRIVATE=github.com cd tests/e2e/ && go mod tidy

build: gen-semver fmt vet ## Build manager binary and E2E tests.
	go build -mod=vendor -ldflags $(LDFLAGS) -o bin/manager main.go
	cd tests/e2e && go build -mod=vendor ./...

build-binary:
	go build -mod=vendor -ldflags $(LDFLAGS) -o bin/manager main.go

run: generate gen-semver fmt vet static-manifests ## Run a controller from your host.
	go run ./main.go

##@ Deployment

static-crd: manifests kustomize ## Copies CRDs to deploy folder.
	$(KUSTOMIZE) build config/crd > deploy/crds/storage.dell.com.crds.all.yaml

static-manager: manifests kustomize ## Creates the operator manifests in deploy folder.
	cd config/manager && $(KUSTOMIZE) edit set image controller=${IMG}
	$(KUSTOMIZE) build config/install > deploy/operator.yaml

# Identity of the operator ServiceAccount that the authorization-boundary policy excludes.
# Override for OLM / custom-namespace / custom-ServiceAccount installs, e.g.:
#   make static-policy OPERATOR_NAMESPACE=openshift-operators POLICY_OUT_DIR=/tmp/policy
# The exclusion is an exact match on system:serviceaccount:<namespace>:<serviceaccount>.
OPERATOR_NAMESPACE ?= dell-csm-operator
OPERATOR_SA_NAME ?= dell-csm-operator-manager-service-account
POLICY_OUT_DIR ?= deploy

# render-policy <kustomize dir> <output file>: build, then resolve the identity placeholders.
define render-policy
set -e ;\
trap 'rm -f $(2).tmp' EXIT ;\
$(KUSTOMIZE) build $(1) > $(2).tmp ;\
sed -e 's|<OPERATOR_NAMESPACE>|$(OPERATOR_NAMESPACE)|g' -e 's|<OPERATOR_SA_NAME>|$(OPERATOR_SA_NAME)|g' $(2).tmp > $(2)
endef

static-policy: kustomize ## Builds the authorization-boundary policy manifests (k8s base, and OpenShift = base + SCC check) into POLICY_OUT_DIR (default: deploy). Set OPERATOR_NAMESPACE / OPERATOR_SA_NAME for non-default installs.
	@echo '$(OPERATOR_NAMESPACE)' | grep -Eq '^[a-z0-9]([-a-z0-9]*[a-z0-9])?$$' || { echo "invalid OPERATOR_NAMESPACE '$(OPERATOR_NAMESPACE)'"; exit 1; }
	@echo '$(OPERATOR_SA_NAME)' | grep -Eq '^[a-z0-9]([-.a-z0-9]*[a-z0-9])?$$' || { echo "invalid OPERATOR_SA_NAME '$(OPERATOR_SA_NAME)'"; exit 1; }
	@mkdir -p $(POLICY_OUT_DIR)
	@$(call render-policy,config/authorization-boundary-policy/base,$(POLICY_OUT_DIR)/authorization-boundary-policy.yaml)
	@$(call render-policy,config/authorization-boundary-policy/ocp,$(POLICY_OUT_DIR)/authorization-boundary-policy-ocp.yaml)
	@if grep -n '<OPERATOR_' $(POLICY_OUT_DIR)/authorization-boundary-policy.yaml $(POLICY_OUT_DIR)/authorization-boundary-policy-ocp.yaml; then \
		echo "unresolved <OPERATOR_...> placeholder in rendered authorization-boundary policy"; exit 1; fi

static-manifests: static-crd static-manager static-policy

##@ Samples

CSM_VERSION ?= v1.19.0

.PHONY: samples
samples: kustomize ## Pre-render bundle.yaml for a CSM release.
	## Usage: make samples CSM_VERSION=v1.19.0
	$(KUSTOMIZE) build samples/$(CSM_VERSION) > samples/$(CSM_VERSION)/bundle.yaml

install: static-crd ## Install CRDs into the K8s cluster specified in ~/.kube/config.
	$(KUSTOMIZE) build config/crd | kubectl apply -f -

uninstall: manifests kustomize ## Uninstall CRDs from the K8s cluster specified in ~/.kube/config.
	$(KUSTOMIZE) build config/crd | kubectl delete -f -

deploy: static-manager ## Deploy controller to the K8s cluster specified in ~/.kube/config.
	$(KUSTOMIZE) build config/default | kubectl apply -f -

undeploy: ## Undeploy controller from the K8s cluster specified in ~/.kube/config.
	$(KUSTOMIZE) build config/default | kubectl delete -f -

##@ Build Dependencies

## Location to install dependencies to
LOCALBIN ?= $(shell pwd)/bin
$(LOCALBIN):
	mkdir -p $(LOCALBIN)

## Tool Binaries
CONTROLLER_GEN ?= $(LOCALBIN)/controller-gen

## Tool Versions
CONTROLLER_TOOLS_VERSION ?= latest

.PHONY: controller-gen
controller-gen: $(CONTROLLER_GEN) ## Download controller-gen locally if necessary. If wrong version is installed, it will be overwritten.
$(CONTROLLER_GEN): $(LOCALBIN)
	test -s $(LOCALBIN)/controller-gen && $(LOCALBIN)/controller-gen --version | grep -q $(CONTROLLER_TOOLS_VERSION) || \
	GOBIN=$(LOCALBIN) go install sigs.k8s.io/controller-tools/cmd/controller-gen@$(CONTROLLER_TOOLS_VERSION)

KUSTOMIZE = $(shell pwd)/bin/kustomize
kustomize: ## Download kustomize locally if necessary.
	$(call go-get-tool,$(KUSTOMIZE),sigs.k8s.io/kustomize/kustomize/v3,v3.8.7)

ENVTEST = $(shell pwd)/bin/setup-envtest
envtest: ## Download envtest-setup locally if necessary.
	$(call go-get-tool,$(ENVTEST),sigs.k8s.io/controller-runtime/tools/setup-envtest,latest)

# go-get-tool will 'go get' any package $2 and install it to $1.
# Resolve tools relative to this Makefile, not the last included metadata file.
PROJECT_DIR := $(abspath $(dir $(firstword $(MAKEFILE_LIST))))
define go-get-tool
@[ -f $(1) ] || { \
set -e ;\
TMP_DIR=$$(mktemp -d) ;\
cd $$TMP_DIR ;\
go mod init tmp ;\
echo "Downloading $(2)@$(3)" ;\
go get $(2)@$(3) ;\
GOBIN=$(PROJECT_DIR)/bin go install $(2) ;\
rm -rf $$TMP_DIR ;\
}
endef

# Format the entire repository using the consistent way.
.PHONY: yamlfmt
yamlfmt: download-yamlfmt
	@find . -name "*.yaml" -o -name "*.yml" | xargs yamlfmt -conf yamlfmt.merged

# Refresh the "officially validated" sentence in the CSV description from release-config.yaml and the certification OCP version list.
.PHONY: update-validated-versions
update-validated-versions:
	../../.github/scripts/update-csv-validated-versions.sh

.PHONY: _bundle
_bundle: update-validated-versions tidy static-manifests gen-semver kustomize ## Generate bundle manifests and metadata, then validate generated files. Set --use-image-digests=true to use SHA ID of image instead of image tag.
	operator-sdk generate kustomize manifests -q
	cd config/manager && $(KUSTOMIZE) edit set image controller=$(IMG)
	$(KUSTOMIZE) build config/manifests | operator-sdk generate bundle -q --overwrite --version $(BUNDLE_VERSION) $(BUNDLE_METADATA_OPTS) --use-image-digests=false
	@echo "Restoring bundle annotations and Dockerfile..."
	@yq eval '.annotations."com.redhat.openshift.versions" = "$(OPENSHIFT_VERSIONS)"' -i bundle/metadata/annotations.yaml
	@sed -i '1s/^.*$$/ARG BASEIMAGE\n\nFROM $$BASEIMAGE as final/' bundle.Dockerfile
	@sed -i '/^LABEL operators\.operatorframework\.io\.test\.config\.v1=tests\/scorecard\//a\
LABEL com.redhat.openshift.versions="$(OPENSHIFT_VERSIONS)"\
LABEL com.redhat.delivery.backport=false\
LABEL com.redhat.delivery.operator.bundle=true' bundle.Dockerfile
	operator-sdk bundle validate ./bundle --select-optional suite=operatorframework

.PHONY: bundle
bundle: download-yamlfmt _bundle
	@echo "Formatting all YAML files in bundle, config, and deploy directories..."
	@find bundle config deploy -type f \( -name "*.yaml" -o -name "*.yml" \) -print0 | xargs -0 -r yamlfmt -conf yamlfmt.merged

	@echo "Formatting any changed YAML files..."
	@git diff --name-only --relative | while IFS= read -r f; do \
		case "$$f" in \
			*.yaml|*.yml) yamlfmt -conf yamlfmt.merged "$$f" ;; \
		esac; \
	done

	@rm -f yamlfmt.merged ./yamlfmt.remote
	@echo "Bundle formatting complete."

download-yamlfmt:
	@if [ ! -f ./yamlfmt.remote ]; then \
		echo "Downloading yamlfmt config from CSM actions..."; \
		git clone --depth 1 git@github.com:dell/actions.git temp-repo; \
		cp temp-repo/.github/configs/yamlfmt/.yamlfmt ./yamlfmt.remote; \
		rm -rf temp-repo; \
	fi
	@if [ -f .yamlfmt ]; then \
		echo "Merging with local .yamlfmt..."; \
		cat .yamlfmt > yamlfmt.merged; \
		echo "" >> yamlfmt.merged; \
		cat ./yamlfmt.remote >> yamlfmt.merged; \
	else \
		echo "Using remote yamlfmt config only..."; \
		cp ./yamlfmt.remote yamlfmt.merged; \
	fi

.PHONY: bundle-build
bundle-build: gen-semver copy-csm-common ## Build the bundle image.
	$(eval include csm-common.mk)
	podman build --pull -f bundle.Dockerfile -t $(BUNDLE_IMG) --build-arg BASEIMAGE=$(CSM_BASEIMAGE) .

.PHONY: bundle-push
bundle-push: gen-semver ## Push the bundle image.
	$(MAKE) podman-push IMG=$(BUNDLE_IMG)

.PHONY: opm
OPM = ./bin/opm
opm: ## Download opm locally if necessary.
ifeq (,$(wildcard $(OPM)))
ifeq (,$(shell which opm 2>/dev/null))
	@{ \
	set -e ;\
	mkdir -p $(dir $(OPM)) ;\
	OS=$(shell go env GOOS) && ARCH=$(shell go env GOARCH) && \
	curl -sSLo $(OPM) https://github.com/operator-framework/operator-registry/releases/download/v1.15.1/$${OS}-$${ARCH}-opm ;\
	chmod +x $(OPM) ;\
	}
else
OPM = $(shell which opm)
endif
endif

# A comma-separated list of bundle images (e.g. make catalog-build BUNDLE_IMGS=example.com/operator-bundle:v0.1.0,example.com/operator-bundle:v1.7.0).
# These images MUST exist in a registry and be pull-able.
BUNDLE_IMGS ?= $(BUNDLE_IMG)

# Set CATALOG_BASE_IMG to an existing catalog image tag to add $BUNDLE_IMGS to that image.
ifneq ($(origin CATALOG_BASE_IMG), undefined)
FROM_INDEX_OPT := --from-index $(CATALOG_BASE_IMG)
endif

# NOTE: Please use `make catalog-build-fbc` instead as we are moving to File based Catalogs
# Build a catalog image by adding bundle images to an empty catalog using the operator package manager tool, 'opm'.
# This recipe invokes 'opm' in 'semver' bundle add mode. For more information on add modes, see:
# https://github.com/operator-framework/community-operators/blob/7f1438c/docs/packaging-operator.md#updating-your-existing-operator
.PHONY: catalog-build
catalog-build: gen-semver opm ## Build a catalog image.
	$(OPM) index add --container-tool podman --mode semver --tag $(CATALOG_IMG) --bundles $(BUNDLE_IMGS) $(FROM_INDEX_OPT)

# Push the catalog image.
.PHONY: catalog-push
catalog-push: gen-semver ## Push a catalog image.
	$(MAKE) podman-push IMG=$(CATALOG_IMG)

# Run linter.
.PHONY: lint
lint: build
	golangci-lint run --fix

# build catalog image with File based catalog file
.PHONY: catalog-build-fbc
catalog-build-fbc:
	podman build --pull . -f catalog.Dockerfile -t quay.io/community-operator-pipeline-prod/dell-csm-operator-catalog:latest
