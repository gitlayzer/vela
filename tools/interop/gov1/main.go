package main

import (
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"time"

	"github.com/nacos-group/nacos-sdk-go/clients"
	"github.com/nacos-group/nacos-sdk-go/clients/config_client"
	"github.com/nacos-group/nacos-sdk-go/common/constant"
	"github.com/nacos-group/nacos-sdk-go/vo"
	"go.uber.org/zap"
)

const sdk = "gov1"

func main() {
	log.SetOutput(io.Discard)
	if err := run(&http.Transport{}); err != nil {
		fmt.Fprintln(os.Stderr, sdk, "FAIL", err)
		os.Exit(1)
	}
	fmt.Println(sdk, "PASS publish read callback update delete cas=unsupported")
}

func run(direct http.RoundTripper) (err error) {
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

	guard := &localTransport{addr: os.Getenv("NACOS_ADDR"), direct: direct}
	http.DefaultTransport = guard
	client, err := clients.NewConfigClient(vo.NacosClientParam{
		ServerConfigs: []constant.ServerConfig{{IpAddr: host, Port: port, Scheme: "http", ContextPath: "/nacos"}},
		ClientConfig: &constant.ClientConfig{
			NamespaceId: namespace, Username: os.Getenv("NACOS_USERNAME"), Password: os.Getenv("NACOS_PASSWORD"),
			TimeoutMs: 3000, NotLoadCacheAtStart: true, CustomLogger: zap.NewNop().Sugar(),
			CacheDir: filepath.Join(dir, "cache"), LogDir: filepath.Join(dir, "logs"),
		},
	})
	if err != nil {
		return errors.New("client initialization failed")
	}
	if !guard.loggedIn.Load() {
		return errors.New("login failed")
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
		} else if value, e := client.GetConfig(key); e != nil || value != "" {
			err = errors.Join(err, errors.New("read after delete failed"))
		}
	}()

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
	if value, e := client.GetConfig(key); e != nil || value != initial {
		return errors.New("initial read failed")
	}
	select {
	case <-ready:
	case <-time.After(15 * time.Second):
		return errors.New("initial callback timeout")
	}
	publish.Content = updated
	if ok, e := client.PublishConfig(publish); e != nil || !ok {
		return errors.New("update failed")
	}
	select {
	case <-changed:
	case <-time.After(15 * time.Second):
		return errors.New("update callback timeout")
	}
	if value, e := client.GetConfig(key); e != nil || value != updated {
		return errors.New("updated read failed")
	}
	return nil
}
