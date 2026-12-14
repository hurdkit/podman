//go:build hurd && !remote

package system

import (
	"context"
	"fmt"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"syscall"

	"github.com/sirupsen/logrus"
	"github.com/spf13/pflag"
	api "go.podman.io/podman/v6/pkg/api/server"
	"go.podman.io/podman/v6/pkg/domain/entities"
	"go.podman.io/podman/v6/pkg/domain/infra"
)

// Hurd has no systemd socket activation, so only an explicit URI
// is supported. This mirrors the linux/freebsd restService,
// minus the activation branch and the cgroup/servicereaper hooks
// (see maybeStartServiceReaper in service_abi_common.go, which
// does not build on Hurd and is therefore not called here).
func restService(ctx context.Context, flags *pflag.FlagSet, cfg *entities.PodmanConfig, opts entities.ServiceOptions) error {
	if opts.URI == "" {
		return fmt.Errorf("no service URI provided (systemd socket activation is not available on Hurd)")
	}

	libpodRuntime, err := infra.GetRuntime(ctx, flags, cfg)
	if err != nil {
		return err
	}

	uri, err := url.Parse(opts.URI)
	if err != nil {
		return fmt.Errorf("%s is an invalid socket destination", opts.URI)
	}

	var listener net.Listener
	switch uri.Scheme {
	case "unix":
		path, err := filepath.Abs(uri.Path)
		if err != nil {
			return err
		}
		if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
			logrus.Warnf("Removing old socket %s failed: %v", path, err)
		}
		listener, err = net.Listen(uri.Scheme, path)
		if err != nil {
			return fmt.Errorf("unable to create socket: %w", err)
		}
	case "tcp":
		if opts.TLSKeyFile == "" || opts.TLSCertFile == "" {
			logrus.Warnf("Using the Podman API service with TCP sockets without TLS is not recommended, please see `podman system service` manpage for details")
		}

		host := uri.Host
		if host == "" {
			host = uri.Opaque
		}
		listener, err = net.Listen(uri.Scheme, host)
		if err != nil {
			return fmt.Errorf("unable to create socket %v: %w", host, err)
		}
	default:
		return fmt.Errorf("API Service endpoint scheme %q is not supported. Try tcp://%s or unix://%s", uri.Scheme, opts.URI, opts.URI)
	}
	libpodRuntime.SetRemoteURI(uri.String())

	for _, val := range []string{"LISTEN_FDS", "LISTEN_PID", "LISTEN_FDNAMES"} {
		if err := os.Unsetenv(val); err != nil {
			return fmt.Errorf("unsetting %s: %w", val, err)
		}
	}

	// Set stdin to /dev/null, so shortnames will not prompt.
	devNullfile, err := os.Open(os.DevNull)
	if err != nil {
		return err
	}
	// Hurd's x/sys/unix has no Dup2; stdlib syscall.Dup2 does.
	if err := syscall.Dup2(int(devNullfile.Fd()), int(os.Stdin.Fd())); err != nil {
		devNullfile.Close()
		return err
	}
	devNullfile.Close()

	server, err := api.NewServerWithSettings(libpodRuntime, listener, opts)
	if err != nil {
		return err
	}
	defer func() {
		if err := server.Shutdown(true); err != nil {
			logrus.Warnf("Error when stopping API service: %s", err)
		}
	}()

	err = server.Serve()
	if listener != nil {
		_ = listener.Close()
	}
	return err
}
