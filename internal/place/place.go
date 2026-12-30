// Package place limits how many test runs go at once on one machine.
package place

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// placesEnv names the variable that lists the ports to use as places, separated by commas.
const placesEnv = "ISTACK_PLACES"

// Take waits for a place. At most two runs go at once on one machine; more starve each
// other. A place is a local port this process holds. The system frees it when the process
// ends, however it ends, so a dead run can't keep one. Projects that use the same ports share
// the limit.
func Take(ctx context.Context, out io.Writer) (io.Closer, error) {
	ports, err := places(os.Getenv(placesEnv))
	if err != nil {
		return nil, err
	}
	var listen net.ListenConfig
	for told := false; ; told = true {
		for _, port := range ports {
			held, err := listen.Listen(ctx, "tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(port)))
			if err == nil {
				return held, nil
			}
			if !errors.Is(err, syscall.EADDRINUSE) {
				return nil, fmt.Errorf("can't use port %d: %w", port, err)
			}
		}
		if !told {
			fmt.Fprintln(out, "Other istack runs are testing on this machine. Waiting for a place...")
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(time.Second):
		}
	}
}

func places(list string) ([]int, error) {
	if list == "" {
		return []int{24391, 24392}, nil
	}
	var ports []int
	for field := range strings.SplitSeq(list, ",") {
		port, err := strconv.Atoi(strings.TrimSpace(field))
		if err != nil || port < 1 || port > 65535 {
			return nil, fmt.Errorf("%s=%q: %q is not a port", placesEnv, list, field)
		}
		ports = append(ports, port)
	}
	return ports, nil
}
