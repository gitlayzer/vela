package main

import (
	"errors"
	"fmt"
	"time"

	"github.com/nacos-group/nacos-sdk-go/v2/clients/config_client"
	"github.com/nacos-group/nacos-sdk-go/v2/vo"
)

// Drive only the official listener API. The parent publishes through Vela and
// interrupts both SDK sockets while this process and its SDK stay alive.
func readThroughRestart(c config_client.IConfigClient) error {
	events := make(chan string, 16)
	p := vo.ConfigParam{DataId: "restart.properties", Group: group}
	p.OnChange = func(ns, g, id, value string) {
		if ns == namespace && g == group && id == "restart.properties" {
			select {
			case events <- value:
			default:
			}
		}
	}
	if c.ListenConfig(p) != nil {
		return errors.New("reader registration failed")
	}
	defer c.CancelListenConfig(p)
	for _, want := range []string{"before", "push1", "push2", "offline", "after"} {
		limit := time.After(45 * time.Second)
		for {
			select {
			case value := <-events:
				if value != "value="+want {
					continue
				}
				fmt.Println("SEEN", want)
			case <-limit:
				return errors.New("missing callback at " + want)
			}
			break
		}
	}
	return nil
}
