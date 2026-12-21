package localstack

import (
	"context"
	"fmt"
	"net"
	"strconv"
)

const loopback = "127.0.0.1"

// freePorts returns n distinct free loopback TCP ports. The listeners stay
// open until all are chosen, so no two are the same.
func freePorts(ctx context.Context, n int) ([]int, error) {
	listeners := make([]net.Listener, 0, n)
	defer func() {
		for _, l := range listeners {
			_ = l.Close()
		}
	}()
	ports := make([]int, 0, n)
	var lc net.ListenConfig
	for range n {
		l, err := lc.Listen(ctx, "tcp", net.JoinHostPort(loopback, "0"))
		if err != nil {
			return nil, fmt.Errorf("find a free port: %w", err)
		}
		listeners = append(listeners, l)
		addr, ok := l.Addr().(*net.TCPAddr)
		if !ok {
			return nil, fmt.Errorf("find a free port: unexpected address %v", l.Addr())
		}
		ports = append(ports, addr.Port)
	}
	return ports, nil
}

// checkPortFree reports an *Error with CodePortInUse when the port cannot be bound.
func checkPortFree(ctx context.Context, port int, what string) error {
	var lc net.ListenConfig
	l, err := lc.Listen(ctx, "tcp", net.JoinHostPort(loopback, strconv.Itoa(port)))
	if err != nil {
		return portInUse(port, what, err)
	}
	return l.Close()
}

func portInUse(port int, what string, cause error) error {
	return &Error{
		Code:    CodePortInUse,
		Message: fmt.Sprintf("port %d (%s) is already in use", port, what),
		Hint:    "stop the program that uses it, or leave the port unset so strait picks a free one",
		Err:     cause,
	}
}
