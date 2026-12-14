//go:build wasmqa

package main

import (
	"bufio"
	"context"
	"flag"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"
)

func sdkEnvironment(endpoint, name, password string) []string {
	env := []string{"NACOS_ADDR=" + endpoint, "NACOS_NAMESPACE=sdk-test", "NACOS_USERNAME=" + name, "NACOS_PASSWORD=" + password, "NO_PROXY=127.0.0.1,localhost", "no_proxy=127.0.0.1,localhost"}
	for _, line := range os.Environ() {
		k, _, _ := strings.Cut(strings.ToUpper(line), "=")
		switch k {
		case "PATH", "SYSTEMROOT", "WINDIR", "COMSPEC", "PATHEXT", "SYSTEMDRIVE", "PROCESSOR_ARCHITECTURE", "TEMP", "TMP", "TMPDIR", "LANG", "LC_ALL":
			env = append(env, line)
		}
	}
	return env
}

// Keep a real Go SDK process alive while replacing both network listeners.
func TestNacosReaderReconnect(t *testing.T) {
	if !*runSDK {
		t.Skip("requires the gov2 client executable")
	}
	args := flag.Args()
	if len(args) != 1 {
		t.Fatal("expected the gov2 client executable")
	}
	s := storeFor(t)
	h := handlerFor(s)
	mustOK(t, s.addSpace(Space{ID: "sdk-test", Name: "SDK reconnect"}))
	app := accessMint(t, h, "sdk-reader", "app", []string{"sdk-test"}, nil)
	k := Key{Namespace: "sdk-test", Group: "DEFAULT_GROUP", DataID: "restart.properties"}
	change := func(ver uint64, label string) {
		text := "value=" + label
		accessCall(t, h, "PUT", "/v1/configs/"+k.String(), testAdmin, bodyJSON(Change{Expected: &ver, Content: &text, Format: "properties"}), 200)
	}
	change(0, "before")
	ctx, cancel := context.WithTimeout(t.Context(), 120*time.Second)
	defer cancel()
	start := func(addr string) (string, func()) {
		l := nacosTestSockets(t, addr)
		g := newNacosGateway(s, false, false, 10)
		stop, e := g.serve(ctx, l, "", "", make(chan error, 2))
		mustOK(t, e)
		return l.httpLn.Addr().String(), stop
	}
	addr, stop := start("127.0.0.1:0")
	defer func() {
		if stop != nil {
			stop()
		}
	}()
	cmd := exec.CommandContext(ctx, args[0])
	cmd.Env = append(sdkEnvironment(addr, app.Name, app.Token), "NACOS_READER_PROBE=1")
	out, e := cmd.StdoutPipe()
	mustOK(t, e)
	mustOK(t, cmd.Start())
	defer func() {
		if cmd.ProcessState == nil {
			cancel()
			_ = cmd.Wait()
		}
	}()
	scan := bufio.NewScanner(out)
	labels := []string{"before", "push1", "push2", "offline", "after"}
	next := 0
	for scan.Scan() {
		label, ok := strings.CutPrefix(scan.Text(), "SEEN ")
		if !ok {
			continue
		}
		if next >= len(labels) || label != labels[next] {
			t.Fatal("callback out of order")
		}
		t.Log("SDK callback", label)
		next++
		if next == len(labels) {
			break
		}
		if label == "push2" {
			stop()
			stop = nil
			if s.hub.count(k) != 0 {
				t.Fatal("old listener leaked")
			}
			change(uint64(next), "offline")
			_, stop = start(addr)
		} else {
			change(uint64(next), labels[next])
		}
	}
	mustOK(t, scan.Err())
	mustOK(t, cmd.Wait())
	if next != len(labels) {
		t.Fatalf("received %d callbacks", next)
	}
}
