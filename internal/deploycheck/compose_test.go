package deploycheck

import (
	"os"
	"regexp"
	"strings"
	"testing"
)

var infraImage = regexp.MustCompile(`ghcr\.io/sukhmanaulakh18/infrapilot@sha256:[0-9a-f]{64}`)

func images(t *testing.T, path string) []string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return infraImage.FindAllString(string(b), -1)
}

// The Compose file and the Kubernetes manifests must run the same signed
// release. Releasing edits one and forgets the other otherwise.
func TestComposeRunsTheSameImagesAsKubernetes(t *testing.T) {
	compose := images(t, "../../deploy/compose/compose.yaml")
	k8s := append(images(t, "../../deploy/k8s/deployment.yaml"), images(t, "../../deploy/k8s/reconciler-deployment.yaml")...)
	if len(compose) != 2 || len(k8s) != 2 {
		t.Fatalf("want 2 pinned images in each, got compose %d, kubernetes %d", len(compose), len(k8s))
	}
	if strings.Join(compose, " ") != strings.Join(k8s, " ") {
		t.Fatalf("compose %v differs from kubernetes %v", compose, k8s)
	}
}

func TestComposeServicesAreHardenedAndBoundToThisMachineByDefault(t *testing.T) {
	b, _ := os.ReadFile("../../deploy/compose/compose.yaml")
	s := string(b)
	for _, want := range []string{"read_only: true", "cap_drop: [ALL]", "no-new-privileges:true", `"${BIND:-127.0.0.1}:`} {
		if !strings.Contains(s, want) {
			t.Errorf("compose.yaml lacks %q", want)
		}
	}
}

// The Render sandbox runs the same signed API image as everything else.
func TestRenderSandboxRunsTheReleasedAPIImage(t *testing.T) {
	root, err := os.ReadFile("../../render.yaml")
	if err != nil {
		t.Fatal(err)
	}
	blueprint, err := os.ReadFile("../../deploy/render/render.yaml")
	if err != nil {
		t.Fatal(err)
	}
	if string(root) != string(blueprint) {
		t.Fatal("render.yaml at the repository root (used by the Deploy to Render button) differs from deploy/render/render.yaml")
	}
	render := images(t, "../../deploy/render/render.yaml")
	k8s := images(t, "../../deploy/k8s/deployment.yaml")
	if len(render) != 1 || len(k8s) != 1 || render[0] != k8s[0] {
		t.Fatalf("render %v differs from kubernetes %v", render, k8s)
	}
}
