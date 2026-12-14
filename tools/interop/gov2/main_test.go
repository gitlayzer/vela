package main

import (
	"crypto/md5"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/nacos-group/nacos-sdk-go/v2/clients/config_client"
	"github.com/nacos-group/nacos-sdk-go/v2/vo"
)

type memoryClient struct {
	config_client.IConfigClient
	value, fault                        string
	listener                            vo.Listener
	limited, matched, rejected, deleted bool
}

func (c *memoryClient) PublishConfig(p vo.ConfigParam) (bool, error) {
	if p.CasMd5 != "" {
		if c.listener != nil {
			return false, errors.New("listener still active")
		}
		if p.CasMd5 != fmt.Sprintf("%x", md5.Sum([]byte(c.value))) {
			c.rejected = true
			switch c.fault {
			case "timeout":
				return false, errors.New("deadline exceeded")
			case "ignored":
				return true, nil
			case "mutated":
				c.value = p.Content
			}
			return false, errors.New("CAS conflict")
		}
		c.matched = true
	}
	c.value = p.Content
	if c.listener != nil {
		c.listener(namespace, p.Group, p.DataId, c.value)
	}
	return true, nil
}

func (c *memoryClient) ListenConfig(p vo.ConfigParam) error {
	c.listener = p.OnChange
	c.listener(namespace, p.Group, p.DataId, c.value)
	return nil
}

func (c *memoryClient) CancelListenConfig(vo.ConfigParam) error {
	c.listener = nil
	return nil
}

func (c *memoryClient) GetConfig(vo.ConfigParam) (string, error) {
	if c.limited {
		c.limited = false
		return "", errors.New("ConfigQueryRequest is limited")
	}
	return c.value, nil
}

func (c *memoryClient) DeleteConfig(vo.ConfigParam) (bool, error) {
	c.deleted = true
	c.value = ""
	return true, nil
}

func TestFlow(t *testing.T) {
	for _, tc := range []struct{ fault, want string }{
		{"", ""},
		{"timeout", "without a recognizable conflict"},
		{"ignored", "was not rejected"},
		{"mutated", "readback failed"},
	} {
		c := &memoryClient{fault: tc.fault, limited: tc.fault == ""}
		err := exercise(c, vo.ConfigParam{Group: group, DataId: "test"})
		if tc.want == "" && err != nil || tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want)) {
			t.Fatalf("fault %q, unexpected result %v", tc.fault, err)
		}
		if !c.matched || !c.rejected || !c.deleted || c.listener != nil {
			t.Fatalf("fault %q, CAS or cleanup incomplete", tc.fault)
		}
	}
}
