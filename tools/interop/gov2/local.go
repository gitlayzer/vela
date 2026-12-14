package main

import (
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"strconv"
	"strings"
	"sync/atomic"
)

const (
	host      = "127.0.0.1"
	namespace = "sdk-test"
	group     = "DEFAULT_GROUP"
	loginPath = "/nacos/v1/auth/users/login"
)

func settings() (uint64, error) {
	addr := os.Getenv("NACOS_ADDR")
	ip, rawPort, _ := strings.Cut(addr, ":")
	port, err := strconv.ParseUint(rawPort, 10, 16)
	if err != nil || ip != host || port == 0 || port+1000 > 65535 || rawPort != strconv.FormatUint(port, 10) {
		return 0, errors.New("NACOS_ADDR must be 127.0.0.1:<port> with port in 1..64535")
	}
	if os.Getenv("NACOS_NAMESPACE") != namespace {
		return 0, errors.New("NACOS_NAMESPACE must be sdk-test")
	}
	if strings.TrimSpace(os.Getenv("NACOS_USERNAME")) == "" || os.Getenv("NACOS_PASSWORD") == "" {
		return 0, errors.New("NACOS_USERNAME and NACOS_PASSWORD are required")
	}
	return port, nil
}

func newDataID() (string, error) {
	var id [16]byte
	if _, err := rand.Read(id[:]); err != nil {
		return "", errors.New("random dataId generation failed")
	}
	return "sdk-" + sdk + "-" + hex.EncodeToString(id[:]), nil
}

// The SDK uses http.Client with the default transport, including for login.
// Restrict every hop and use a direct transport with no environment proxy.
type localTransport struct {
	addr     string
	direct   http.RoundTripper
	loggedIn atomic.Bool
}

func (t *localTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	if r.Response != nil || r.URL.Scheme != "http" || r.URL.Host != t.addr || r.URL.User != nil {
		if r.Body != nil {
			r.Body.Close()
		}
		return nil, errors.New("unexpected destination or redirect")
	}
	resp, err := t.direct.RoundTrip(r)
	if err != nil || r.URL.Path != loginPath || resp.StatusCode != http.StatusOK {
		return resp, err
	}

	// Both constructors can succeed after a failed login. Validate the reply
	// before allowing writes, then give the original bytes back to the SDK.
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	var reply struct {
		Token string `json:"accessToken"`
		TTL   int64  `json:"tokenTtl"`
	}
	if err != nil || json.Unmarshal(body, &reply) != nil || reply.Token == "" || reply.TTL <= 0 {
		return nil, errors.New("invalid login response")
	}
	resp.Body = io.NopCloser(bytes.NewReader(body))
	t.loggedIn.Store(true)
	return resp, nil
}
