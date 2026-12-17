package main

import (
	"fmt"
	"net"
	"testing"
)

func TestIsInternalURL(t *testing.T) {
	tests := []struct {
		url  string
		port int
		want bool
	}{
		{"data:text/html,hi", 0, true},
		{"/local/page", 0, true},
		{"http://127.0.0.1:5000/", 5000, true},
		{"http://localhost:5000/chat", 5000, true},
		{"https://example.com/", 5000, false},
		{"http://192.168.1.5:5000/", 5000, true}, // 后端端口放行
		{"http://192.168.1.5:8080/", 5000, false},
		{"file:///etc/passwd", 0, false},
		{"not a url %%", 0, false},
	}
	for _, tt := range tests {
		got := isInternalURL(tt.url, tt.port)
		if got != tt.want {
			t.Errorf("isInternalURL(%q, %d) = %v, want %v", tt.url, tt.port, got, tt.want)
		}
	}
}

func TestPortAvailability(t *testing.T) {
	// 找一个确实空闲的端口：让 OS 分配
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := ln.Addr().(*net.TCPAddr).Port
	_ = ln.Close()

	if !isPortAvailable(port) {
		t.Errorf("port %d (just closed) should be available", port)
	}

	// 占用后应变为不可用
	ln2, err := net.Listen("tcp", fmt.Sprintf("0.0.0.0:%d", port))
	if err != nil {
		t.Fatal(err)
	}
	defer ln2.Close()
	if isPortAvailable(port) {
		t.Errorf("port %d (held) should NOT be available", port)
	}
}

func TestCheckBackendHealth(t *testing.T) {
	// 起一个假的 /health 服务
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	port := ln.Addr().(*net.TCPAddr).Port

	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go func(c net.Conn) {
				defer c.Close()
				buf := make([]byte, 1024)
				_, _ = c.Read(buf)
				_, _ = c.Write([]byte("HTTP/1.1 200 OK\r\nContent-Length: 2\r\nConnection: close\r\n\r\nok"))
			}(conn)
		}
	}()

	if !checkBackendHealth(port) {
		t.Errorf("health check should pass against fake 200 server on %d", port)
	}
}

func TestFindBackendPath(t *testing.T) {
	// 显式路径 + resources 目录都应能找到刚构建的后端
	path, err := findBackendPath("resources/go-magic.exe", "resources")
	if err != nil {
		t.Skipf("backend binary not built yet: %v", err)
	}
	if path == "" {
		t.Error("expected a backend path")
	}

	// 仅通过资源目录也应定位到后端（打包后的关键路径）
	path2, err := findBackendPath("", "resources")
	if err != nil {
		t.Skipf("backend binary not built yet: %v", err)
	}
	if path2 == "" {
		t.Error("expected a backend path via resourceDir")
	}
}

func TestRestartDelay(t *testing.T) {
	if restartDelay(0) <= 0 {
		t.Error("restartDelay(0) should be positive")
	}
	if restartDelay(10) > 15*1e9 {
		t.Error("restartDelay should cap at 15s")
	}
	for i := 0; i < 10; i++ {
		if restartDelay(i) <= 0 {
			t.Errorf("restartDelay(%d) should be positive", i)
		}
	}
}
