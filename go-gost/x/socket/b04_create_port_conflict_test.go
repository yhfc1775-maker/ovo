package socket

import (
	"fmt"
	"net"
	"strings"
	"testing"

	corelogger "github.com/go-gost/core/logger"
	"github.com/go-gost/x/config"
	xlogger "github.com/go-gost/x/logger"
	"github.com/go-gost/x/registry"
)

// B-04: AddService（createServices）路径在端口冲突时也必须打
// port_conflict: 标记，与 updateServices 同口径（C-04），
// 否则面板无法把孤儿监听者占口与其它创建失败区分开。

func TestB04CreateServicesPortConflictMarked(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	port := ln.Addr().(*net.TCPAddr).Port

	corelogger.SetDefault(xlogger.Nop())
	r19SeedSocketConfig(t, &config.Config{})
	name := "b04-conflict-svc"
	registry.ServiceRegistry().Unregister(name)
	t.Cleanup(func() { registry.ServiceRegistry().Unregister(name) })

	cfg := config.ServiceConfig{Name: name, Addr: fmt.Sprintf("127.0.0.1:%d", port)}
	err = createServices(createServicesRequest{Data: []config.ServiceConfig{cfg}})
	if err == nil || !strings.Contains(err.Error(), "port_conflict") {
		t.Fatalf("bind conflict err = %v, want port_conflict marker", err)
	}
	if !strings.Contains(err.Error(), "address already in use") {
		t.Fatalf("bind conflict err must keep the underlying bind detail, got %v", err)
	}
}
