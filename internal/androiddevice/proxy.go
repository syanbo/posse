package androiddevice

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/netip"
	"os/exec"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

type Proxy struct {
	Host   string `json:"host"`
	Port   string `json:"port"`
	Bypass string `json:"bypass"`
	PAC    bool   `json:"pac"`
}

func (p Proxy) Enabled() bool { return p.Host != "" || p.PAC }

var proxyHost = regexp.MustCompile(`^[a-zA-Z0-9]([a-zA-Z0-9-]{0,61}[a-zA-Z0-9])?(\.[a-zA-Z0-9]([a-zA-Z0-9-]{0,61}[a-zA-Z0-9])?)*$`)

func (p Proxy) normalized() (Proxy, error) {
	p.Host = strings.TrimSpace(p.Host)
	p.Port = strings.TrimSpace(p.Port)
	value, err := strconv.ParseUint(p.Port, 10, 16)
	if p.PAC || len(p.Host) > 253 || !proxyHost.MatchString(p.Host) || value == 0 || err != nil {
		return Proxy{}, errors.New("enter a proxy hostname and a port between 1 and 65535")
	}
	p.Port = strconv.Itoa(int(value))
	if strings.TrimSpace(p.Bypass) == "" {
		p.Bypass = ""
		return p, nil
	}
	var domains []string
	for _, s := range strings.Split(p.Bypass, ",") {
		s = strings.ToLower(strings.TrimSpace(s))
		if !validBypassEntry(s) {
			return Proxy{}, errors.New("enter comma-separated domains in the proxy bypass list")
		}
		if !slices.Contains(domains, s) {
			domains = append(domains, s)
		}
	}
	p.Bypass = strings.Join(domains, ",")
	return p, nil
}

func validBypassEntry(s string) bool {
	if s == "*" {
		return true
	}
	if len(s) == 0 || len(s) > 255 {
		return false
	}
	if _, err := netip.ParseAddr(s); err == nil {
		return true
	}
	if _, err := netip.ParsePrefix(s); err == nil {
		return true
	}
	host := strings.TrimPrefix(s, "*.")
	if host == s {
		host = strings.TrimPrefix(s, ".")
	}
	return proxyHost.MatchString(host)
}

type WiFiProxy struct {
	Proxy
	Network string `json:"network"`
	SSID    string `json:"ssid"`
}

func (d Device) proxyRequest(ctx context.Context, request []byte) (WiFiProxy, error) {
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	out, err := d.runHelper(ctx, "WifiProxy", request)
	if err != nil {
		return WiFiProxy{}, err
	}
	var reply struct {
		WiFiProxy
		Error string `json:"error"`
	}
	if json.Unmarshal(out, &reply) != nil {
		return WiFiProxy{}, errors.New("Android did not return the Wi-Fi proxy settings")
	}
	switch reply.Error {
	case "":
		if reply.Network != "" {
			return reply.WiFiProxy, nil
		}
	case "permission":
		return WiFiProxy{}, errors.New("Android denied access to the current Wi-Fi proxy")
	case "disconnected":
		return WiFiProxy{}, errors.New("connect Android to Wi-Fi to manage its proxy")
	case "changed":
		return WiFiProxy{}, errors.New("Android Wi-Fi or its proxy changed; refresh and try again")
	case "pending":
		return WiFiProxy{}, errors.New("the Wi-Fi proxy was saved but Android has not applied it to this connection")
	case "rejected":
		return WiFiProxy{}, errors.New("Android rejected the Wi-Fi proxy change")
	}
	return WiFiProxy{}, errors.New("this Android device does not allow direct Wi-Fi proxy management")
}

func (d Device) Proxy(ctx context.Context) (WiFiProxy, error) {
	return d.proxyRequest(ctx, []byte("{}"))
}
func (d Device) SetProxy(ctx context.Context, before WiFiProxy, want Proxy) error {
	if before.Network == "" {
		return errors.New("refresh the current Android Wi-Fi network first")
	}
	if want != (Proxy{}) {
		var err error
		want, err = want.normalized()
		if err != nil {
			return err
		}
	}
	input, err := json.Marshal(struct {
		Proxy
		Network  string `json:"network"`
		Expected Proxy  `json:"expected"`
	}{want, before.Network, before.Proxy})
	if err != nil {
		return err
	}
	got, err := d.proxyRequest(ctx, input)
	priorNetwork, _, _ := strings.Cut(before.Network, "/")
	currentNetwork, _, _ := strings.Cut(got.Network, "/")
	if err == nil && (currentNetwork != priorNetwork || got.Proxy != want) {
		return errors.New("Android did not confirm the Wi-Fi proxy change")
	}
	return err
}
func (d Device) WiFiSettings(ctx context.Context) error {
	return startResult(d.run(ctx, "shell", "am", "start", "-W", "--user", "current", "-a", "android.settings.WIFI_SETTINGS"))
}

func MacProxyCandidates(ctx context.Context) ([]Proxy, bool, error) {
	data, err := exec.CommandContext(ctx, "/usr/sbin/scutil", "--proxy").Output()
	if err != nil {
		return nil, false, err
	}
	var lan []string
	ifaces, _ := net.Interfaces()
	for _, iface := range ifaces {
		if !strings.HasPrefix(iface.Name, "en") || iface.Flags&net.FlagUp == 0 {
			continue
		}
		addrs, _ := iface.Addrs()
		for _, addr := range addrs {
			ip, _, err := net.ParseCIDR(addr.String())
			if err == nil && ip.To4() != nil && ip.IsGlobalUnicast() {
				lan = append(lan, ip.String())
			}
		}
	}
	p, local := macProxyCandidates(string(data), lan)
	return p, local, nil
}

func macProxyCandidates(snapshot string, lan []string) ([]Proxy, bool) {
	values := map[string]string{}
	nested := 0
	for _, line := range strings.Split(snapshot, "\n") {
		line = strings.TrimSpace(line)
		if line == "}" {
			if nested > 0 {
				nested--
			}
			continue
		}
		key, v, ok := strings.Cut(line, " : ")
		if strings.HasSuffix(line, "{") && ok {
			nested++
			continue
		}
		if ok && nested == 0 {
			values[key] = v
		}
	}
	var out []Proxy
	var local bool
	for _, protocol := range []string{"HTTP", "HTTPS"} {
		if values[protocol+"Enable"] != "1" {
			continue
		}
		host, port := values[protocol+"Proxy"], values[protocol+"Port"]
		hosts := []string{host}
		if strings.EqualFold(host, "localhost") || net.ParseIP(host).IsLoopback() {
			local = true
			hosts = lan
		}
		for _, name := range hosts {
			p, err := (Proxy{Host: name, Port: port}).normalized()
			if err == nil && !slices.Contains(out, p) {
				out = append(out, p)
			}
		}
	}
	return out, local
}
