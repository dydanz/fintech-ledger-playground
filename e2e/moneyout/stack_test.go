//go:build e2e

package moneyout_test

// The stack driver (platform plan K3.7): what the suite does to the stack
// besides its HTTP calls and Kafka, behind one interface, so the same
// scenarios run on the compose project (E2E_STACK=compose, the default:
// make test-money-out-e2e) or on the kind cluster Flux deployed with the
// ci overlays (E2E_STACK=kube: make k8s-e2e-money-out). HTTP and Kafka are
// the same addresses on both: compose publishes them on 127.0.0.1, and on
// kind the Kafka listener `host` is a NodePort on 127.0.0.1:19094 while
// kubeStack keeps a port-forward per HTTP service, restarted whenever it
// drops (a pod restarted by a scenario).

import (
	"archive/tar"
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"
	"sync"
	"time"
)

type stack interface {
	// open prepares the stack for the suite (kube: the port-forwards); close undoes it.
	open() error
	close()
	// cli runs a money-out-middleware command (route, policy, recon,
	// breaker, resolve) with the service's own configuration: its stdout,
	// or stdout and stderr together.
	cli(stdoutOnly bool, args ...string) ([]byte, error)
	// psql runs one statement in database db as an owner of its tables.
	psql(db, sql string) (string, error)
	// momKey is the text of money-out-middleware's signing key file.
	momKey() ([]byte, error)
	// logs is everything a service logged since it (last) started.
	logs(svc string) (string, error)
	// restart stops a service and starts it again, and waits until it serves.
	restart(svc string) error
	// stop stops services ("kafka" included) gracefully; kill stops them at
	// once (SIGKILL); start starts them again and waits until they serve.
	stop(svcs ...string) error
	kill(svcs ...string) error
	start(svcs ...string) error
	// routing and setRouting read and replace MOM's routing.yaml; setRouting
	// returns once every MOM instance could have reloaded it.
	routing() ([]byte, error)
	setRouting(b []byte) error
}

// stk is the stack E2E_STACK names (compose by default).
var stk = newStack(env("E2E_STACK", "compose"))

func newStack(kind string) stack {
	switch kind {
	case "compose":
		return composeStack{}
	case "kube":
		return &kubeStack{}
	}
	fmt.Fprintf(os.Stderr, "e2e: E2E_STACK=%s: want compose or kube\n", kind)
	os.Exit(2)
	return nil
}

// --- compose: the calls the suite made before K3.7, unchanged -------------

// composeStack runs docker compose in the suite's project (COMPOSE_* from
// scripts/money-out-e2e.sh).
type composeStack struct{}

// e2eRouting is the routing file the e2e compose project mounts into both
// MOM instances (MOM_ROUTING_RELOAD 1s).
const e2eRouting = "../../deploy/e2e/money-out/routing.yaml"

func (composeStack) open() error { return nil }
func (composeStack) close()      {}

func dockerCompose(args ...string) *exec.Cmd {
	return exec.Command("docker", append([]string{"compose"}, args...)...)
}

func (composeStack) cli(stdoutOnly bool, args ...string) ([]byte, error) {
	c := dockerCompose(append([]string{"run", "--rm", "--no-deps", "-T", "money-out-middleware"}, args...)...)
	if stdoutOnly {
		return c.Output()
	}
	return c.CombinedOutput()
}

func (composeStack) psql(db, sql string) (string, error) {
	out, err := dockerCompose("exec", "-T", "postgres", "psql", "-U", env("POSTGRES_USER", "auth"), "-d", db, "-tAc", sql).CombinedOutput()
	return strings.TrimSpace(string(out)), err
}

func (composeStack) momKey() ([]byte, error) {
	out, err := dockerCompose("cp", "money-out-middleware:/keys/mom-signing.key", "-").Output()
	if err != nil {
		return nil, err
	}
	tr := tar.NewReader(bytes.NewReader(out))
	if _, err := tr.Next(); err != nil {
		return nil, err
	}
	return io.ReadAll(tr)
}

func (composeStack) logs(svc string) (string, error) {
	out, err := dockerCompose("logs", "--no-color", svc).CombinedOutput()
	return string(out), err
}

func composeRun(args ...string) error {
	if out, err := dockerCompose(args...).CombinedOutput(); err != nil {
		return fmt.Errorf("docker compose %s: %v\n%s", strings.Join(args, " "), err, out)
	}
	return nil
}

func (composeStack) restart(svc string) error { return composeRun("restart", svc) }
func (composeStack) stop(svcs ...string) error {
	return composeRun(append([]string{"stop"}, svcs...)...)
}
func (composeStack) kill(svcs ...string) error {
	return composeRun(append([]string{"kill", "-s", "SIGKILL"}, svcs...)...)
}
func (composeStack) start(svcs ...string) error {
	return composeRun(append([]string{"up", "-d", "--wait", "--no-deps"}, svcs...)...)
}

func (composeStack) routing() ([]byte, error) { return os.ReadFile(e2eRouting) }
func (composeStack) setRouting(b []byte) error {
	if err := os.WriteFile(e2eRouting, b, 0o644); err != nil {
		return err
	}
	time.Sleep(2500 * time.Millisecond) // MOM_ROUTING_RELOAD
	return nil
}

// --- kube: the kind cluster, overlays/ci (make k8s-e2e-money-out) ---------

// kubeStack drives the cluster with kubectl (KUBECONFIG, context
// kind-ledger: scripts/k8s/e2e-money-out.sh checks it). The money-out
// Kustomizations are suspended for the run (the script), so Flux doesn't undo
// a scaled-down service or a changed routing.yaml halfway through a scenario.
type kubeStack struct {
	stopForwards context.CancelFunc
	wg           sync.WaitGroup
}

// The namespace of each service the suite touches.
func kubeNS(svc string) string {
	switch {
	case strings.HasPrefix(svc, "bank-sim-"):
		return "partners"
	case svc == "ledger-api":
		return "core"
	}
	return "money-out"
}

// kubeForwards are the port-forwards that give the suite compose's
// addresses (helpers_test.go): local port, namespace, service, its port.
var kubeForwards = []struct {
	local   int
	ns, svc string
	remote  int
}{
	{18085, "money-out", "money-out-middleware", 8085},
	{18087, "money-out", "payout-adapter", 8087},
	{18081, "core", "ledger-api", 8081},
	{18181, "money-out", "bank-middleware-a", 8086},
	{18182, "money-out", "bank-middleware-b", 8086},
	{18183, "money-out", "bank-middleware-c", 8086},
	{18184, "money-out", "bank-middleware-d", 8086},
	{18191, "partners", "bank-sim-a", 8090},
	{18192, "partners", "bank-sim-b", 8090},
	{18193, "partners", "bank-sim-c", 8090},
	{18194, "partners", "bank-sim-d", 8090},
}

func kubectl(args ...string) *exec.Cmd { return exec.Command("kubectl", args...) }

func kubeRun(args ...string) error {
	if out, err := kubectl(args...).CombinedOutput(); err != nil {
		return fmt.Errorf("kubectl %s: %v\n%s", strings.Join(args, " "), err, out)
	}
	return nil
}

func (k *kubeStack) open() error {
	if out, err := kubectl("config", "current-context").Output(); err != nil || strings.TrimSpace(string(out)) != "kind-ledger" {
		return fmt.Errorf("kubectl context %q, want kind-ledger (KUBECONFIG=.local/kubeconfig)", strings.TrimSpace(string(out)))
	}
	ctx, cancel := context.WithCancel(context.Background())
	k.stopForwards = cancel
	logDir := env("E2E_KUBE_LOGS", "../../.local/k8s-e2e-money-out")
	_ = os.MkdirAll(logDir, 0o755)
	for _, f := range kubeForwards {
		k.wg.Add(1)
		go func() { // one port-forward, started again whenever it ends (its pod went away)
			defer k.wg.Done()
			log, _ := os.OpenFile(fmt.Sprintf("%s/port-forward-%d.log", logDir, f.local), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
			defer log.Close()
			for ctx.Err() == nil {
				c := exec.CommandContext(ctx, "kubectl", "-n", f.ns, "port-forward", "svc/"+f.svc, fmt.Sprintf("%d:%d", f.local, f.remote))
				c.Stdout, c.Stderr = log, log
				_ = c.Run()
				select {
				case <-ctx.Done():
				case <-time.After(500 * time.Millisecond):
				}
			}
		}()
	}
	return nil
}

func (k *kubeStack) close() {
	if k.stopForwards != nil {
		k.stopForwards()
		k.wg.Wait()
	}
}

// cli runs the command in the running money-out-middleware container: the
// same image, environment, keys and routing file as the service (compose
// starts a one-off container of the service instead; the image is distroless,
// so this execs the binary itself).
func (k *kubeStack) cli(stdoutOnly bool, args ...string) ([]byte, error) {
	c := kubectl(append([]string{"-n", "money-out", "exec", "deploy/money-out-middleware", "-c", "money-out-middleware", "--", "/app"}, args...)...)
	if stdoutOnly {
		return c.Output()
	}
	return c.CombinedOutput()
}

// psql runs in the CNPG primary as its local superuser (compose: the auth
// user, which owns every table the suite reads or writes).
func (k *kubeStack) psql(db, sql string) (string, error) {
	pod, err := kubectl("-n", "data", "get", "pod", "-l", "cnpg.io/cluster=ledger-pg,cnpg.io/instanceRole=primary", "-o", "name").Output()
	if err != nil || len(bytes.TrimSpace(pod)) == 0 {
		return "", fmt.Errorf("the CNPG primary: %v", err)
	}
	out, err := kubectl("-n", "data", "exec", "-i", strings.TrimSpace(string(pod)), "-c", "postgres", "--",
		"psql", "-X", "-v", "ON_ERROR_STOP=1", "-d", db, "-tAc", sql).CombinedOutput()
	return strings.TrimSpace(string(out)), err
}

// momKey is read from the Secret External Secrets writes for MOM's keys
// volume (the container has no shell or tar for a copy).
func (k *kubeStack) momKey() ([]byte, error) {
	out, err := kubectl("-n", "money-out", "get", "secret", "money-out-middleware-keys", "-o", `jsonpath={.data.mom-signing\.key}`).Output()
	if err != nil {
		return nil, err
	}
	return base64.StdEncoding.DecodeString(string(out))
}

func (k *kubeStack) logs(svc string) (string, error) {
	out, err := kubectl("-n", kubeNS(svc), "logs", "-l", "app.kubernetes.io/name="+svc, "--all-containers", "--tail=-1", "--max-log-requests=10").CombinedOutput()
	return string(out), err
}

// scaleDown scales the Deployments to 0 and waits until their pods are gone;
// force deletes them at once instead of the usual grace period.
func scaleDown(force bool, svcs ...string) error {
	for _, s := range svcs {
		if err := kubeRun("-n", kubeNS(s), "scale", "deployment/"+s, "--replicas=0"); err != nil {
			return err
		}
		if force {
			_ = kubeRun("-n", kubeNS(s), "delete", "pod", "-l", "app.kubernetes.io/name="+s, "--grace-period=0", "--force", "--wait=false")
		}
	}
	for _, s := range svcs {
		if err := kubeRun("-n", kubeNS(s), "wait", "--for=delete", "pod", "-l", "app.kubernetes.io/name="+s, "--timeout=2m"); err != nil {
			return err
		}
	}
	return nil
}

func scaleUp(svcs ...string) error {
	for _, s := range svcs {
		if err := kubeRun("-n", kubeNS(s), "scale", "deployment/"+s, "--replicas=1"); err != nil {
			return err
		}
	}
	for _, s := range svcs {
		if err := kubeRun("-n", kubeNS(s), "rollout", "status", "deployment/"+s, "--timeout=3m"); err != nil {
			return err
		}
	}
	return nil
}

// Kafka is the Strimzi cluster ledger (namespace data, one broker, pod
// ledger-dual-role-0). Stopping it: pause the operator's reconciliation, then
// delete its StrimziPodSet (the pod goes; the volume stays); starting it:
// resume, and the operator makes the pod set again on the same volume.
const (
	kafkaPodSet = "ledger-dual-role"
	kafkaPod    = "ledger-dual-role-0"
)

func kafkaStop(force bool) error {
	if err := kubeRun("-n", "data", "annotate", "--overwrite", "kafka/ledger", "strimzi.io/pause-reconciliation=true"); err != nil {
		return err
	}
	if err := kubeRun("-n", "data", "wait", "kafka/ledger", "--for=condition=ReconciliationPaused", "--timeout=2m"); err != nil {
		return err
	}
	if err := kubeRun("-n", "data", "delete", "strimzipodset", kafkaPodSet, "--wait=false"); err != nil {
		return err
	}
	if force {
		_ = kubeRun("-n", "data", "delete", "pod", kafkaPod, "--grace-period=0", "--force", "--wait=false")
	}
	return kubeRun("-n", "data", "wait", "--for=delete", "pod/"+kafkaPod, "--timeout=3m")
}

func kafkaStart() error {
	if err := kubeRun("-n", "data", "annotate", "kafka/ledger", "strimzi.io/pause-reconciliation-"); err != nil {
		return err
	}
	for end := time.Now().Add(5 * time.Minute); kubeRun("-n", "data", "get", "pod/"+kafkaPod) != nil; time.Sleep(2 * time.Second) {
		if time.Now().After(end) {
			return fmt.Errorf("the operator didn't make %s again within 5 minutes", kafkaPod)
		}
	}
	if err := kubeRun("-n", "data", "wait", "pod/"+kafkaPod, "--for=condition=Ready", "--timeout=5m"); err != nil {
		return err
	}
	return kubeRun("-n", "data", "wait", "kafka/ledger", "--for=condition=Ready", "--timeout=5m")
}

func (k *kubeStack) restart(svc string) error {
	if err := scaleDown(false, svc); err != nil {
		return err
	}
	return scaleUp(svc)
}

func (k *kubeStack) halt(force bool, svcs ...string) error {
	var deploys []string
	for _, s := range svcs {
		if s == "kafka" {
			if err := kafkaStop(force); err != nil {
				return err
			}
			continue
		}
		deploys = append(deploys, s)
	}
	if len(deploys) == 0 {
		return nil
	}
	return scaleDown(force, deploys...)
}

func (k *kubeStack) stop(svcs ...string) error { return k.halt(false, svcs...) }
func (k *kubeStack) kill(svcs ...string) error { return k.halt(true, svcs...) }

func (k *kubeStack) start(svcs ...string) error {
	var deploys []string
	for _, s := range svcs {
		if s == "kafka" {
			if kubeRun("-n", "data", "get", "pod/"+kafkaPod) == nil && kubeRun("-n", "data", "get", "strimzipodset", kafkaPodSet) == nil {
				continue // running
			}
			if err := kafkaStart(); err != nil {
				return err
			}
			continue
		}
		deploys = append(deploys, s)
	}
	if len(deploys) == 0 {
		return nil
	}
	return scaleUp(deploys...)
}

// kubeRouting is the ConfigMap that the ci overlay mounts in both MOM
// instances in place of money-out-routing: deploy/e2e/money-out/routing.yaml,
// the file composeStack edits.
const kubeRouting = "money-out-routing-e2e"

func (k *kubeStack) routing() ([]byte, error) {
	return kubectl("-n", "money-out", "get", "configmap", kubeRouting, "-o", `jsonpath={.data.routing\.yaml}`).Output()
}

// setRouting replaces the ConfigMap, then nudges the kubelet (a pod
// annotation makes it sync the pod, and so the mounted file, now rather than
// within a minute or so) and waits until both MOM instances have reloaded
// it: each pod's latest transfer.routing_config is a reload to another
// config_version (a hash of the file) than the one it ran before the patch.
// Not "a reload logged since the patch": --since-time has whole seconds, so
// the previous change's reload (the last test's cleanup, a moment earlier)
// matched, and the suite went on with an instance on the old file (dry run
// #228: TestOrch_06's bank signal flapped between the two instances).
func (k *kubeStack) setRouting(b []byte) error {
	var pods []string
	for _, svc := range []string{"money-out-middleware", "money-out-middleware-2"} {
		out, err := kubectl("-n", "money-out", "get", "pod", "-l", "app.kubernetes.io/name="+svc, "-o", "name").Output()
		if err != nil {
			return err
		}
		pods = append(pods, strings.Fields(string(out))...)
	}
	before := map[string]string{}
	for _, pod := range pods {
		v, _, err := routingVersion(pod)
		if err != nil {
			return err
		}
		before[pod] = v
	}
	patch, _ := json.Marshal(map[string]any{"data": map[string]string{"routing.yaml": string(b)}})
	if err := kubeRun("-n", "money-out", "patch", "configmap", kubeRouting, "--type=merge", "-p", string(patch)); err != nil {
		return err
	}
	for _, pod := range pods {
		_ = kubeRun("-n", "money-out", "annotate", "--overwrite", pod, "e2e.ledger/routing-sync="+fmt.Sprint(time.Now().UnixNano()))
		for end := time.Now().Add(2 * time.Minute); ; time.Sleep(time.Second) {
			v, reason, err := routingVersion(pod)
			if err != nil {
				return err
			}
			if reason == "invalid_config" {
				return fmt.Errorf("%s refused the routing file (transfer.routing_config invalid_config)", pod)
			}
			if reason == "reloaded" && v != before[pod] {
				break
			}
			if time.Now().After(end) {
				return fmt.Errorf("%s didn't reload routing.yaml within 2 minutes (still %s)", pod, before[pod])
			}
		}
	}
	return nil
}

// routingVersion is the config_version and reason of pod's latest
// transfer.routing_config event.
func routingVersion(pod string) (version, reason string, err error) {
	out, err := kubectl("-n", "money-out", "logs", pod).Output()
	if err != nil {
		return "", "", fmt.Errorf("logs of %s: %w", pod, err)
	}
	for _, line := range strings.Split(string(out), "\n") {
		if !strings.Contains(line, `"transfer.routing_config"`) {
			continue
		}
		var e struct {
			Event         string `json:"event"`
			Reason        string `json:"reason"`
			ConfigVersion string `json:"config_version"`
		}
		if json.Unmarshal([]byte(line), &e) == nil && e.Event == "transfer.routing_config" {
			version, reason = e.ConfigVersion, e.Reason
		}
	}
	return version, reason, nil
}
