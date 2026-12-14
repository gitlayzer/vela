// Use with the sample data in `-demo` mode. This example never logs the content.
package main

import (
	"context"
	"errors"
	"flag"
	"log"
	"os"
	"os/signal"
	"strings"

	"github.com/gitlayzer/vela/client"
)

func main() {
	addr := flag.String("server", "http://127.0.0.1:8790", "Vela base URL")
	ns := flag.String("namespace", "prod", "namespace")
	group := flag.String("group", "gateway", "group")
	id := flag.String("id", "api-gateway.yaml", "Data ID")
	instance := flag.String("instance", os.Getenv("VELA_INSTANCE"), "stable instance ID for gray releases")
	var extra []client.Key
	flag.Func("also", "additional namespace/group/dataId (repeatable)", func(s string) error {
		ns, rest, _ := strings.Cut(s, "/")
		group, id, _ := strings.Cut(rest, "/")
		k := client.Key{Namespace: ns, Group: group, DataID: id}
		if !k.Valid() {
			return errors.New("expected namespace/group/dataId")
		}
		extra = append(extra, k)
		return nil
	})
	flag.Parse()
	c := client.Client{BaseURL: *addr, Token: os.Getenv("VELA_READ_TOKEN"), Instance: *instance}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	key := client.Key{Namespace: *ns, Group: *group, DataID: *id}
	apply := func(k client.Key, v client.Value) error {
		log.Printf("key=%s version=%d deleted=%t bytes=%d", k.String(), v.Version, v.Deleted, len(v.Content))
		// Decode and validate before atomically replacing the application's active settings.
		return nil
	}
	var err error
	if len(extra) == 0 {
		err = c.Watch(ctx, key, func(v client.Value) error { return apply(key, v) })
	} else {
		err = c.WatchMany(ctx, append([]client.Key{key}, extra...), apply)
	}
	if err != nil && !errors.Is(err, context.Canceled) {
		log.Fatal(err)
	}
}
