package config

import (
	"bufio"
	"io"
	"net"
	"net/http"
	"testing"
	"time"
)

func TestSOCKS5RemoteDNS(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	result := make(chan string, 1)
	go func() {
		c, err := listener.Accept()
		if err != nil {
			result <- err.Error()
			return
		}
		defer c.Close()
		c.SetDeadline(time.Now().Add(5 * time.Second))
		b := make([]byte, 2)
		if _, err = io.ReadFull(c, b); err != nil {
			result <- err.Error()
			return
		}
		methods := make([]byte, int(b[1]))
		if _, err = io.ReadFull(c, methods); err != nil {
			result <- err.Error()
			return
		}
		c.Write([]byte{5, 0})
		h := make([]byte, 5)
		if _, err = io.ReadFull(c, h); err != nil {
			result <- err.Error()
			return
		}
		if h[0] != 5 || h[1] != 1 || h[3] != 3 {
			result <- "not a domain SOCKS CONNECT"
			return
		}
		domain := make([]byte, int(h[4]))
		if _, err = io.ReadFull(c, domain); err != nil {
			result <- err.Error()
			return
		}
		port := make([]byte, 2)
		io.ReadFull(c, port)
		c.Write([]byte{5, 0, 0, 1, 127, 0, 0, 1, 0, 80})
		req, err := http.ReadRequest(bufio.NewReader(c))
		if err != nil {
			result <- err.Error()
			return
		}
		req.Body.Close()
		io.WriteString(c, "HTTP/1.1 200 OK\r\nContent-Length: 2\r\nConnection: close\r\n\r\nOK")
		result <- string(domain)
	}()
	client, err := HTTPClient("socks5://"+listener.Addr().String(), 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := client.Get("http://nonexistent.test/check")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	content, err := io.ReadAll(resp.Body)
	if err != nil || string(content) != "OK" {
		t.Fatalf("response %q, %v", content, err)
	}
	if host := <-result; host != "nonexistent.test" {
		t.Fatalf("proxy received %q", host)
	}
}
func TestBadProxy(t *testing.T) {
	for _, s := range []string{"socks5://localhost", "vmess://localhost:10808", "garbage"} {
		if _, err := HTTPClient(s, time.Second); err == nil {
			t.Errorf("invalid accepted: %s", s)
		}
	}
}
