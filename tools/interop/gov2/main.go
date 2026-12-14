package main

import (
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/nacos-group/nacos-sdk-go/v2/clients"
	"github.com/nacos-group/nacos-sdk-go/v2/clients/config_client"
	"github.com/nacos-group/nacos-sdk-go/v2/common/constant"
	"github.com/nacos-group/nacos-sdk-go/v2/common/logger"
	"github.com/nacos-group/nacos-sdk-go/v2/util"
	"github.com/nacos-group/nacos-sdk-go/v2/vo"
	"go.uber.org/zap"
	"google.golang.org/grpc/grpclog"
)

const sdk = "gov2"

func main() {
	log.SetOutput(io.Discard)
	grpclog.SetLoggerV2(grpclog.NewLoggerV2(io.Discard, io.Discard, io.Discard))
	logger.SetLogger(&logger.NacosLogger{SugaredLogger: zap.NewNop().Sugar()})
	// Keep machine-wide proxy settings and optional app labels out of the test.
	os.Setenv("NO_PROXY", "*")
	os.Setenv("NACOS_CLIENT_LOCAL_IP", host)
	os.Unsetenv("nacos_app_conn_labels")
	os.Unsetenv("nacos_config_gray_label")
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, sdk, "FAIL", err)
		os.Exit(1)
	}
	if os.Getenv("NACOS_READER_PROBE") == "1" {
		fmt.Println(sdk, "PASS read-only application, consecutive pushes, reconnect and resync")
		return
	}
	fmt.Println(sdk, "PASS publish read callback update delete cas=matched,stale-rejected")
}

func run() (err error) {
	port, err := settings()
	if err != nil {
		return err
	}
	id, err := newDataID()
	if err != nil {
		return err
	}
	dir, err := os.MkdirTemp("", "nacos-"+sdk+"-*")
	if err != nil {
		return errors.New("temporary directory creation failed")
	}
	defer func() {
		if recover() != nil {
			err = errors.New("unexpected SDK panic")
		}
		if os.RemoveAll(dir) != nil {
			err = errors.Join(err, errors.New("temporary directory cleanup failed"))
		}
	}()

	guard := &localTransport{addr: os.Getenv("NACOS_ADDR"), direct: &http.Transport{}}
	http.DefaultTransport = guard
	client, err := clients.NewConfigClient(vo.NacosClientParam{
		ServerConfigs: []constant.ServerConfig{{IpAddr: host, Port: port, GrpcPort: port + 1000, Scheme: "http", ContextPath: "/nacos"}},
		ClientConfig: &constant.ClientConfig{
			NamespaceId: namespace, Username: os.Getenv("NACOS_USERNAME"), Password: os.Getenv("NACOS_PASSWORD"),
			TimeoutMs: 3000, NotLoadCacheAtStart: true, DisableUseSnapShot: true,
			ClientIP: host, TLSCfg: constant.TLSConfig{Appointed: true},
			CacheDir: filepath.Join(dir, "cache"), LogDir: filepath.Join(dir, "logs"),
		},
	})
	if err != nil {
		return errors.New("client initialization failed")
	}
	if !guard.loggedIn.Load() {
		return errors.New("login failed")
	}
	defer client.CloseClient()
	if os.Getenv("NACOS_READER_PROBE") == "1" {
		return readThroughRestart(client)
	}
	fmt.Printf("%s dataId=%s\n", sdk, id)
	return exercise(client, vo.ConfigParam{DataId: id, Group: group})
}

func exercise(client config_client.IConfigClient, key vo.ConfigParam) (err error) {
	const initial, updated = "initial", "updated"
	publish := key
	publish.Content = initial
	if ok, e := client.PublishConfig(publish); e != nil || !ok {
		return errors.New("initial publish failed")
	}
	defer func() {
		if ok, e := client.DeleteConfig(key); e != nil || !ok {
			err = errors.Join(err, errors.New("delete failed"))
		} else if !readsAs(client, key, "") {
			err = errors.Join(err, errors.New("read after delete failed"))
		}
	}()
	if err := checkUpdate(client, key, initial, updated); err != nil {
		return err
	}
	return checkCAS(client, key, updated)
}

// In v2.3.6 listener refreshes share a five-query burst with GetConfig.
func readsAs(client config_client.IConfigClient, key vo.ConfigParam, want string) bool {
	for attempt := 0; ; attempt++ {
		value, err := client.GetConfig(key)
		if err == nil {
			return value == want
		}
		if attempt == 5 || !strings.Contains(err.Error(), "ConfigQueryRequest is limited") {
			return false
		}
		time.Sleep(210 * time.Millisecond)
	}
}

func checkUpdate(client config_client.IConfigClient, key vo.ConfigParam, initial, updated string) (err error) {
	// Register before the first GetConfig seeds the snapshot. A cold listener
	// must see the initial value before we issue the update.
	ready, changed := make(chan struct{}, 1), make(chan struct{}, 1)
	listen := key
	listen.OnChange = func(ns, g, id, value string) {
		if ns != namespace || g != key.Group || id != key.DataId {
			return
		}
		var event chan struct{}
		switch value {
		case initial:
			event = ready
		case updated:
			event = changed
		}
		select {
		case event <- struct{}{}:
		default:
		}
	}
	if client.ListenConfig(listen) != nil {
		return errors.New("listen failed")
	}
	defer func() {
		if client.CancelListenConfig(key) != nil {
			err = errors.Join(err, errors.New("cancel listen failed"))
		}
	}()
	if !readsAs(client, key, initial) {
		return errors.New("initial read failed")
	}
	select {
	case <-ready:
	case <-time.After(15 * time.Second):
		return errors.New("initial callback timeout")
	}
	publish := key
	publish.Content = updated
	if ok, e := client.PublishConfig(publish); e != nil || !ok {
		return errors.New("update failed")
	}
	select {
	case <-changed:
	case <-time.After(15 * time.Second):
		return errors.New("update callback timeout")
	}
	if !readsAs(client, key, updated) {
		return errors.New("updated read failed")
	}
	return nil
}

func checkCAS(client config_client.IConfigClient, key vo.ConfigParam, current string) error {
	p := key
	p.CasMd5 = util.Md5(current)
	p.Content = "committed"
	if ok, err := client.PublishConfig(p); err != nil || !ok {
		return errors.New("matching CAS failed")
	}
	if !readsAs(client, key, p.Content) {
		return errors.New("matching CAS readback failed")
	}
	// Reuse the old digest. The public API returns only the failure message.
	// A timeout or a permission error must not count as a CAS conflict.
	p.Content = "stale"
	ok, err := client.PublishConfig(p)
	if ok || err == nil {
		return errors.New("stale CAS was not rejected")
	}
	message := strings.ToLower(err.Error())
	if !strings.Contains(message, "cas") && !strings.Contains(message, "md5") &&
		!strings.Contains(message, "conflict") && !strings.Contains(message, "concurrent") && !strings.Contains(message, "stale") {
		return errors.New("stale CAS failed without a recognizable conflict")
	}
	if !readsAs(client, key, "committed") {
		return errors.New("stale CAS readback failed")
	}
	return nil
}
