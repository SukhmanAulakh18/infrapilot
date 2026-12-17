//go:build integration

package k8sstore

// Runs against a real Kubernetes API server (a kind cluster is enough). It needs:
//   K8S_API_URL, K8S_TOKEN_FILE, K8S_CA_FILE   the reconciler's own identity, with deploy/kubernetes-backend's role
//   K8S_ADMIN_CONTEXT                          a kubectl context with admin rights, used only to poke at the result
// and is skipped when they are not set. scripts/k8s-test.sh sets them up for a kind cluster.

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/SukhmanAulakh18/infrapilot/internal/policy"
	"github.com/SukhmanAulakh18/infrapilot/internal/reconciler"
)

func kubectl(t *testing.T, ctx string, stdin string, args ...string) (string, error) {
	t.Helper()
	cmd := exec.Command("kubectl", append([]string{"--context", ctx}, args...)...)
	if stdin != "" {
		cmd.Stdin = strings.NewReader(stdin)
	}
	out, err := cmd.CombinedOutput()
	return string(out), err
}

func TestAKubernetesNamespaceIsRealOnARealCluster(t *testing.T) {
	api, tok, ca, admin := os.Getenv("K8S_API_URL"), os.Getenv("K8S_TOKEN_FILE"), os.Getenv("K8S_CA_FILE"), os.Getenv("K8S_ADMIN_CONTEXT")
	if api == "" || tok == "" || ca == "" || admin == "" {
		t.Skip("set K8S_API_URL, K8S_TOKEN_FILE, K8S_CA_FILE and K8S_ADMIN_CONTEXT (scripts/k8s-test.sh does)")
	}
	b, err := New(api, tok, ca, "", fence{})
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	stamp := fmt.Sprint(time.Now().Unix() % 100000)
	dev := "acme-it" + stamp + "d"
	prod := "acme-it" + stamp + "p"
	theirs := "acme-it" + stamp + "x"
	spec := func(id, name string, env policy.Env) reconciler.Desired {
		return reconciler.Desired{ID: id, Spec: policy.Request{Type: policy.Kubernetes, Tenant: "acme", Env: env, Name: name, CPUCores: 2, MemoryGB: 4, MaxPods: 2}}
	}
	dd, pd := spec("req-it"+stamp+"1", dev, policy.Dev), spec("req-it"+stamp+"2", prod, policy.Prod)
	t.Cleanup(func() {
		for _, n := range []string{dev, prod, theirs} {
			_, _ = kubectl(t, admin, "", "delete", "pvc", "--all", "-n", n, "--wait=false")
			_, _ = kubectl(t, admin, "", "delete", "ns", n, "--wait=false")
		}
	})

	t.Run("apply makes the namespace and Has, Drift agree", func(t *testing.T) {
		for _, d := range []reconciler.Desired{dd, pd} {
			if err := b.Apply(ctx, 1, d); err != nil {
				t.Fatal(err)
			}
			if has, err := b.Has(ctx, d); err != nil || !has {
				t.Fatalf("has: %v %v", has, err)
			}
			if drift, err := b.Drift(ctx, d); err != nil || len(drift) != 0 {
				t.Fatalf("a fresh namespace has not drifted on a real server: %v %v", drift, err)
			}
			if err := b.Apply(ctx, 1, d); err != nil { // idempotent
				t.Fatalf("second apply: %v", err)
			}
		}
	})

	pod := func(n string) string {
		return fmt.Sprintf(`{"apiVersion":"v1","kind":"Pod","metadata":{"name":"%s"},"spec":{"containers":[{"name":"c","image":"registry.k8s.io/pause:3.9"}]}}`, n)
	}
	t.Run("a pod that names no size is admitted, and the pod quota is enforced", func(t *testing.T) {
		for i := 1; i <= 2; i++ {
			if out, err := kubectl(t, admin, pod(fmt.Sprint("p", i)), "create", "-n", dev, "-f", "-"); err != nil {
				t.Fatalf("pod %d must start under the quota thanks to the default limits: %s", i, out)
			}
		}
		out, err := kubectl(t, admin, pod("p3"), "create", "-n", dev, "-f", "-")
		if err == nil || !strings.Contains(out, "exceeded quota") {
			t.Fatalf("the third pod is past max_pods=2 and must be refused: %v %s", err, out)
		}
	})

	t.Run("production enforces the restricted pod security level, development does not", func(t *testing.T) {
		out, err := kubectl(t, admin, pod("bare"), "create", "-n", prod, "-f", "-")
		if err == nil || !strings.Contains(out, "PodSecurity") {
			t.Fatalf("an unhardened pod must be refused in prod: %v %s", err, out)
		}
	})

	t.Run("each hand-made change is found, and a repair puts it all back", func(t *testing.T) {
		_, _ = kubectl(t, admin, "", "patch", "resourcequota", "infrapilot-quota", "-n", dev, "--type=merge", "-p", `{"spec":{"hard":{"pods":"200","requests.cpu":"64"}}}`)
		_, _ = kubectl(t, admin, "", "delete", "networkpolicy", "default-deny-ingress", "-n", dev)
		_, _ = kubectl(t, admin, "", "label", "ns", dev, "pod-security.kubernetes.io/enforce=privileged", "--overwrite")
		got, err := b.Drift(ctx, dd)
		if err != nil {
			t.Fatal(err)
		}
		all := strings.Join(got, " | ")
		for _, w := range []string{"pod quota: approved 2, live 200", "cpu quota: approved 2 cores, live 64 cores", "deny-all ingress policy: approved present, live missing", "pod security level: approved baseline, live privileged"} {
			if !strings.Contains(all, w) {
				t.Errorf("drift must say %q\n got: %s", w, all)
			}
		}
		if err := b.Repair(ctx, 1, dd); err != nil {
			t.Fatal(err)
		}
		if after, err := b.Drift(ctx, dd); err != nil || len(after) != 0 {
			t.Fatalf("after repair: %v %v", after, err)
		}
	})

	t.Run("a namespace it did not make is left alone", func(t *testing.T) {
		if out, err := kubectl(t, admin, "", "create", "ns", theirs); err != nil {
			t.Fatal(out)
		}
		d := spec("req-it"+stamp+"3", theirs, policy.Dev)
		if err := b.Apply(ctx, 1, d); err == nil || !strings.Contains(err.Error(), "refusing to touch") {
			t.Fatalf("apply: %v", err)
		}
		if err := b.Retire(ctx, 1, d); err == nil {
			t.Fatal("retire must refuse too")
		}
		if out, err := kubectl(t, admin, "", "get", "ns", theirs, "-o", "name"); err != nil {
			t.Fatalf("it must still exist: %s", out)
		}
		// The backend refusing is the first guard. The admission policy is the second, and it holds even
		// if the backend had a bug: the same credential, going straight at the API, is turned away.
		for _, c := range []struct{ method, path string }{
			{http.MethodDelete, "/api/v1/namespaces/" + theirs},
			{http.MethodDelete, "/api/v1/namespaces/default/resourcequotas/anything"},
		} {
			code, body, err := b.do(ctx, c.method, c.path, "application/json", nil)
			if err != nil || code < 400 || code == http.StatusNotFound {
				t.Errorf("%s %s must be refused by admission, got %d %s %v", c.method, c.path, code, body, err)
			}
		}
	})

	t.Run("a retirement waits for stored data, then deletes the namespace", func(t *testing.T) {
		claim := `{"apiVersion":"v1","kind":"PersistentVolumeClaim","metadata":{"name":"data"},"spec":{"accessModes":["ReadWriteOnce"],"resources":{"requests":{"storage":"1Mi"}}}}`
		if out, err := kubectl(t, admin, claim, "create", "-n", dev, "-f", "-"); err != nil {
			t.Fatal(out)
		}
		if err := b.Retire(ctx, 1, dd); err == nil || !strings.Contains(err.Error(), "persistent volume claims") {
			t.Fatalf("stored data blocks the retirement: %v", err)
		}
		_, _ = kubectl(t, admin, "", "delete", "pvc", "data", "-n", dev, "--wait=true", "--timeout=60s")
		if err := b.Retire(ctx, 1, dd); err != nil {
			t.Fatal(err)
		}
		for i := 0; i < 60; i++ {
			if _, err := kubectl(t, admin, "", "get", "ns", dev, "-o", "name"); err != nil {
				return // gone
			}
			time.Sleep(2 * time.Second)
		}
		t.Fatal("the namespace was not deleted")
	})
}
