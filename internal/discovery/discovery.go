package discovery

import (
	"context"
	"fmt"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
	"time"

	"audiolink/internal/winutil"
)

type Service struct {
	Name   string
	Serial string
	Kind   string // connect | pairing
	IP     string
	Port   int
	Addr   string
}

type AdbDevice struct {
	Serial  string
	State   string
	Product string
	Model   string
	Device  string
}

var (
	mdnsRe   = regexp.MustCompile(`^(\S+)(?:\s+\(\d+\))?\s+(_adb-tls-(?:connect|pairing)\._tcp)\s+(\d{1,3}(?:\.\d{1,3}){3}):(\d+)`)
	deviceRe = regexp.MustCompile(`^(\S+)\s+(\S+)(?:\s+(.*))?$`)
)

func run(adb string, timeout time.Duration, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, adb, args...)
	winutil.Hide(cmd)
	out, err := cmd.CombinedOutput()
	if ctx.Err() == context.DeadlineExceeded {
		return string(out), fmt.Errorf("adb 超时")
	}
	return string(out), err
}

func MDNS(adb string, timeout time.Duration) ([]Service, error) {
	out, err := run(adb, timeout, "mdns", "services")
	if err != nil && strings.TrimSpace(out) == "" {
		return nil, err
	}
	var out2 []Service
	for _, line := range strings.Split(out, "\n") {
		m := mdnsRe.FindStringSubmatch(strings.TrimSpace(line))
		if m == nil {
			continue
		}
		port, _ := strconv.Atoi(m[4])
		kind := "connect"
		if strings.Contains(m[2], "pairing") {
			kind = "pairing"
		}
		name := m[1]
		serial := serialFromMDNS(name)
		out2 = append(out2, Service{
			Name:   name,
			Serial: serial,
			Kind:   kind,
			IP:     m[3],
			Port:   port,
			Addr:   netJoin(m[3], port),
		})
	}
	return out2, nil
}

func serialFromMDNS(name string) string {
	s := strings.TrimSuffix(name, ".")
	s = strings.TrimPrefix(s, "adb-")
	if i := strings.LastIndex(s, "-"); i > 0 {
		return s[:i]
	}
	return s
}

func netJoin(ip string, port int) string {
	return ip + ":" + strconv.Itoa(port)
}

func Devices(adb string, timeout time.Duration) ([]AdbDevice, error) {
	out, err := run(adb, timeout, "devices", "-l")
	if err != nil && strings.TrimSpace(out) == "" {
		return nil, err
	}
	var devs []AdbDevice
	for _, line := range strings.Split(out, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "List of devices") || strings.HasPrefix(line, "*") {
			continue
		}
		m := deviceRe.FindStringSubmatch(line)
		if m == nil {
			continue
		}
		d := AdbDevice{Serial: m[1], State: m[2]}
		for _, f := range strings.Fields(m[3]) {
			switch {
			case strings.HasPrefix(f, "product:"):
				d.Product = strings.TrimPrefix(f, "product:")
			case strings.HasPrefix(f, "model:"):
				d.Model = strings.TrimPrefix(f, "model:")
			case strings.HasPrefix(f, "device:"):
				d.Device = strings.TrimPrefix(f, "device:")
			}
		}
		devs = append(devs, d)
	}
	return devs, nil
}

func Connect(adb, endpoint string, timeout time.Duration) (string, error) {
	return run(adb, timeout, "connect", endpoint)
}

func Props(adb, serial string, timeout time.Duration) map[string]string {
	out, err := run(adb, timeout, "-s", serial, "shell", "getprop")
	if err != nil && strings.TrimSpace(out) == "" {
		return nil
	}
	props := make(map[string]string)
	re := regexp.MustCompile(`^\[([^\]]+)\]: \[(.*)\]$`)
	for _, line := range strings.Split(out, "\n") {
		if m := re.FindStringSubmatch(strings.TrimSpace(line)); m != nil {
			props[m[1]] = m[2]
		}
	}
	return props
}

func Pair(adb, endpoint, code string, timeout time.Duration) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, adb, "pair", endpoint)
	cmd.Stdin = strings.NewReader(code + "\n")
	winutil.Hide(cmd)
	out, err := cmd.CombinedOutput()
	if ctx.Err() == context.DeadlineExceeded {
		return string(out), fmt.Errorf("配对超时")
	}
	return string(out), err
}

func Shell(adb, serial string, timeout time.Duration, args ...string) string {
	full := append([]string{"-s", serial, "shell"}, args...)
	out, _ := run(adb, timeout, full...)
	return out
}

// RestartADB recreates the adb server. After a PC reboot the server can start
// before Wi-Fi is ready, leaving the mDNS discovery daemon bound to no active
// interface; restarting it restores discovery.
func RestartADB(adb string, timeout time.Duration) error {
	kill := exec.Command(adb, "kill-server")
	winutil.Hide(kill)
	_ = kill.Run()
	time.Sleep(500 * time.Millisecond)
	out, err := run(adb, timeout, "start-server")
	if err != nil {
		return fmt.Errorf("start-server: %v %s", err, strings.TrimSpace(out))
	}
	time.Sleep(300 * time.Millisecond)
	return nil
}
