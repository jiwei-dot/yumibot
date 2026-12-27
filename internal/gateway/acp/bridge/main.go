// Command bridge runs inside the networkless worker. Translate the CLI's
// loopback HTTP proxy transport to the single slot-local Unix socket.
package main

import (
	"io"
	"net"
	"os"
	"os/exec"
)

func main() {
	listener, err := net.Listen("tcp4", "127.0.0.1:8080")
	if err != nil {
		os.Exit(1)
	}
	go func() {
		for {
			c, err := listener.Accept()
			if err != nil {
				return
			}
			go forward(c)
		}
	}()
	cmd := exec.Command("/usr/local/bin/antigravity", os.Args[1:]...)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	if cmd.Run() != nil {
		os.Exit(1)
	}
}

func forward(client net.Conn) {
	defer client.Close()
	upstream, err := net.Dial("unix", "/slot/.acp-proxy.sock")
	if err != nil {
		return
	}
	defer upstream.Close()
	go func() {
		io.Copy(upstream, client)
		upstream.(*net.UnixConn).CloseWrite()
	}()
	io.Copy(client, upstream)
}
