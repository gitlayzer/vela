package main

import (
	"math/rand/v2"
	"net"
	"strconv"
	"testing"
)

func nacosTestSockets(t *testing.T, addr string) *nacosSockets {
	t.Helper()
	var err error
	for range 20 {
		var l *nacosSockets
		candidate := addr
		if addr == "127.0.0.1:0" {
			// Windows can hand out a whole run of ephemeral ports above 64535.
			candidate = net.JoinHostPort("127.0.0.1", strconv.Itoa(20000+rand.IntN(27000)))
		}
		l, err = bindNacos(candidate, false)
		if err == nil {
			t.Cleanup(l.close)
			return l
		}
	}
	t.Fatal(err)
	return nil
}
func TestNacosBind(t *testing.T) {
	for _, addr := range []string{"localhost", "127.0.0.1:64536", "127.0.0.1:0", "0.0.0.0:8848"} {
		if l, e := bindNacos(addr, false); e == nil {
			l.close()
			t.Fatal("invalid endpoint accepted")
		}
	}
	l := nacosTestSockets(t, "127.0.0.1:0")
	if l.rpcLn.Addr().(*net.TCPAddr).Port-l.httpLn.Addr().(*net.TCPAddr).Port != 1000 {
		t.Fatal("port offset")
	}
	addr := l.httpLn.Addr().String()
	l.httpLn.Close()
	if pair, e := bindNacos(addr, false); e == nil {
		pair.close()
		t.Fatal("second bind should fail")
	}
	ln, e := net.Listen("tcp", addr)
	mustOK(t, e)
	ln.Close()
}
