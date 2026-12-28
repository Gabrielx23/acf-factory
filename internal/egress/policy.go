package egress

import (
	"errors"
	"fmt"
	"net"
	"net/netip"
	"net/url"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
)

const (
	ReasonInvalidTarget    = "invalid_target"
	ReasonRawIPForbidden   = "raw_ip_forbidden"
	ReasonGitHubForbidden  = "github_forbidden"
	ReasonNotAllowlisted   = "not_allowlisted"
	ReasonRelativeURI      = "relative_uri"
	ReasonHostMismatch     = "host_mismatch"
	ReasonUserinfo         = "userinfo_forbidden"
	ReasonUnsupportedProto = "unsupported_scheme"
	ReasonPrivateIPBlocked = "private_ip_blocked"
	ReasonIPv6Blocked      = "ipv6_blocked"
	ReasonDNSFailed        = "dns_failed"
	ReasonDialFailed       = "dial_failed"
)

var (
	ErrInvalidClientID  = errors.New("invalid client id")
	ErrInvalidAllowlist = errors.New("invalid allowlist")
	ErrInvalidTarget    = errors.New("invalid host:port target")
	ErrRawIPForbidden   = errors.New("raw IP addresses are forbidden")
	ErrGitHubForbidden  = errors.New("GitHub hosts are forbidden on the egress allowlist")
	ErrClientNotFound   = errors.New("egress client not found")
	ErrInvalidBindAddr  = errors.New("invalid bind address")

	clientIDRe = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,62}$`)
	// Require multi-label FQDN with alphabetic or punycode TLD so single-label names,
	// wildcards, and non-canonical IPv4 literals (127.1, 0177.0.0.1, 0x7f.0.0.1) fail closed.
	fqdnRe       = regexp.MustCompile(`^([a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?\.)+([a-z]{2,63}|xn--[a-z0-9-]{1,59})$`)
	hostTargetRe = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?(\.[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?)*$`)

	extraBlockedPrefixes = []netip.Prefix{
		netip.MustParsePrefix("0.0.0.0/8"),
		netip.MustParsePrefix("100.64.0.0/10"),   // CGNAT (RFC 6598)
		netip.MustParsePrefix("192.0.0.0/24"),    // IETF protocol assignments
		netip.MustParsePrefix("198.18.0.0/15"),   // Benchmarking
		netip.MustParsePrefix("240.0.0.0/4"),     // Reserved / broadcast
		netip.MustParsePrefix("64:ff9b::/96"),    // NAT64 well-known
		netip.MustParsePrefix("64:ff9b:1::/48"),  // NAT64 local-use
		netip.MustParsePrefix("100::/64"),        // Discard-only
		netip.MustParsePrefix("2001:2::/48"),     // Benchmarking
		netip.MustParsePrefix("::ffff:0:0:0/96"), // IPv4-translated
	}
)

// Policy is an immutable compiled per-client host:port and host_ports allowlist.
type Policy struct {
	clientID     string
	allowed      map[string]struct{}
	entries      []string
	hostPorts    map[int]struct{}
	hostPortList []int
}

func (p *Policy) ClientID() string { return p.clientID }

func (p *Policy) Entries() []string { return slices.Clone(p.entries) }

func (p *Policy) HostPorts() []int { return slices.Clone(p.hostPortList) }

func (p *Policy) Allows(normalizedHostPort string) bool {
	if p == nil {
		return false
	}
	_, ok := p.allowed[normalizedHostPort]
	return ok
}

func (p *Policy) AllowsHostPort(port int) bool {
	if p == nil {
		return false
	}
	_, ok := p.hostPorts[port]
	return ok
}

// IsHostPortAlias reports whether host is a reserved internal alias for host_ports forwarding.
func IsHostPortAlias(host string) bool {
	h := strings.ToLower(host)
	return h == "host.acf.internal" || h == "host.docker.internal"
}

// ValidateHostTarget rejects empty, unsafe, port-suffixed, unspecified/wildcard IP,
// zoned IPv6, or invalid hostname targets for host_ports forwarding.
func ValidateHostTarget(host string) error {
	if host == "" || hasUnsafeChars(host) || strings.ContainsAny(host, "/@?#") {
		return fmt.Errorf("%w: invalid host target %q", ErrInvalidTarget, host)
	}
	if addr, err := netip.ParseAddr(host); err == nil {
		if addr.Zone() != "" || addr.IsUnspecified() || addr.Unmap().IsUnspecified() {
			return fmt.Errorf("%w: wildcard/unspecified or zoned host target %q is forbidden", ErrInvalidTarget, host)
		}
		return nil
	}
	if strings.Contains(host, ":") {
		return fmt.Errorf("%w: host target %q must not include a port", ErrInvalidTarget, host)
	}
	h := strings.ToLower(host)
	if len(h) > 253 || !hostTargetRe.MatchString(h) {
		return fmt.Errorf("%w: invalid host target %q", ErrInvalidTarget, host)
	}
	lastDot := strings.LastIndexByte(h, '.')
	tld := h[lastDot+1:]
	for i := 0; i < len(tld); i++ {
		if tld[i] >= 'a' && tld[i] <= 'z' {
			return nil
		}
	}
	return fmt.Errorf("%w: invalid host target %q", ErrInvalidTarget, host)
}

// ValidateClientID checks immutable client id syntax (matching internal/clients).
func ValidateClientID(id string) error {
	if !clientIDRe.MatchString(id) {
		return fmt.Errorf("%w: %q", ErrInvalidClientID, id)
	}
	return nil
}

// DefaultAllowlist returns SPIKE-01 Section 6 required outbound host:port endpoints.
// Updater and telemetry hosts remain blocked unless explicitly allowlisted.
func DefaultAllowlist(harness string) ([]string, error) {
	switch harness {
	case "claude":
		return []string{
			"api.anthropic.com:443",
			"claude.ai:443",
			"claude.com:443",
			"platform.claude.com:443",
		}, nil
	case "agy":
		return []string{
			"accounts.google.com:443",
			"oauth2.googleapis.com:443",
			"antigravity.google:443",
			"www.googleapis.com:443",
			"cloudcode-pa.googleapis.com:443",
			"daily-cloudcode-pa.googleapis.com:443",
			"aicode.googleapis.com:443",
		}, nil
	default:
		return nil, fmt.Errorf("unsupported harness %q", harness)
	}
}

// CompilePolicy re-validates a raw client allowlist and returns an immutable Policy.
func CompilePolicy(clientID string, rawEntries []string) (*Policy, error) {
	return CompilePolicyWithHostPorts(clientID, rawEntries, nil)
}

// CompilePolicyWithHostPorts re-validates raw allowlist entries and host_ports and returns an immutable Policy.
func CompilePolicyWithHostPorts(clientID string, rawEntries []string, rawHostPorts []int) (*Policy, error) {
	if err := ValidateClientID(clientID); err != nil {
		return nil, err
	}
	if len(rawEntries) == 0 && len(rawHostPorts) == 0 {
		return nil, fmt.Errorf("%w: allowlist cannot be empty", ErrInvalidAllowlist)
	}
	allowed := make(map[string]struct{}, len(rawEntries))
	entries := make([]string, 0, len(rawEntries))
	for _, raw := range rawEntries {
		norm, err := NormalizeHostPort(raw)
		if err != nil {
			return nil, fmt.Errorf("%w: %q: %w", ErrInvalidAllowlist, raw, err)
		}
		if _, dup := allowed[norm]; !dup {
			allowed[norm] = struct{}{}
			entries = append(entries, norm)
		}
	}
	sort.Strings(entries)

	hostPorts := make(map[int]struct{}, len(rawHostPorts))
	hostPortList := make([]int, 0, len(rawHostPorts))
	for _, port := range rawHostPorts {
		if port < 1 || port > 65535 {
			return nil, fmt.Errorf("%w: invalid host_port %d", ErrInvalidAllowlist, port)
		}
		if _, dup := hostPorts[port]; !dup {
			hostPorts[port] = struct{}{}
			hostPortList = append(hostPortList, port)
		}
	}
	slices.Sort(hostPortList)

	return &Policy{
		clientID:     clientID,
		allowed:      allowed,
		entries:      entries,
		hostPorts:    hostPorts,
		hostPortList: hostPortList,
	}, nil
}

// NormalizeHostPort strictly validates and normalizes a hostname:port entry.
func NormalizeHostPort(raw string) (string, error) {
	if raw == "" || hasUnsafeChars(raw) {
		return "", fmt.Errorf("%w: empty or unsafe characters", ErrInvalidTarget)
	}
	if strings.HasPrefix(raw, "[") {
		return "", ErrRawIPForbidden
	}
	host, portStr, err := net.SplitHostPort(raw)
	if err != nil || host == "" {
		return "", fmt.Errorf("%w: must be host:port", ErrInvalidTarget)
	}
	if _, err := parseStrictPort(portStr); err != nil {
		return "", fmt.Errorf("%w: %v", ErrInvalidTarget, err)
	}
	h := strings.ToLower(host)
	if _, err := netip.ParseAddr(h); err == nil {
		return "", ErrRawIPForbidden
	}
	if len(h) > 253 || !fqdnRe.MatchString(h) || h == "localhost" || strings.HasSuffix(h, ".localhost") || IsHostPortAlias(h) {
		return "", fmt.Errorf("%w: invalid hostname %q", ErrInvalidTarget, host)
	}
	if h == "github.com" || strings.HasSuffix(h, ".github.com") {
		return "", ErrGitHubForbidden
	}
	return net.JoinHostPort(h, portStr), nil
}

// CheckResolvedIP enforces the anti-SSRF and IPv6-escape dial guard on a resolved IP.
func CheckResolvedIP(addr netip.Addr, allowIPv6 bool) (string, bool) {
	if !addr.IsValid() || addr.Zone() != "" {
		return ReasonPrivateIPBlocked, false
	}
	addr = addr.Unmap()
	if addr.IsUnspecified() || addr.IsLoopback() || addr.IsPrivate() ||
		addr.IsLinkLocalUnicast() || addr.IsLinkLocalMulticast() ||
		addr.IsInterfaceLocalMulticast() || addr.IsMulticast() {
		return ReasonPrivateIPBlocked, false
	}
	for _, pfx := range extraBlockedPrefixes {
		if pfx.Contains(addr) {
			return ReasonPrivateIPBlocked, false
		}
	}
	if addr.Is6() && !allowIPv6 {
		return ReasonIPv6Blocked, false
	}
	return "", true
}

// FormatProxyURL validates a proxy listener host:port and formats http://host:port
// without a trailing slash or userinfo (matching cmd/factory-helper parseProxyAddr).
func FormatProxyURL(hostPort string) (string, error) {
	if hostPort == "" || hasUnsafeChars(hostPort) || strings.ContainsAny(hostPort, "/@?#") {
		return "", fmt.Errorf("invalid proxy host:port %q", hostPort)
	}
	host, portStr, err := net.SplitHostPort(hostPort)
	if err != nil || host == "" || hasUnsafeChars(host) || strings.ContainsAny(host, "/@?#") {
		return "", fmt.Errorf("invalid proxy host:port %q", hostPort)
	}
	if _, err := parseStrictPort(portStr); err != nil {
		return "", fmt.Errorf("invalid proxy port: %w", err)
	}
	joined := net.JoinHostPort(host, portStr)
	formatted := "http://" + joined
	u, err := url.Parse(formatted)
	if err != nil || u.Scheme != "http" || u.Host != joined || u.User != nil || u.Path != "" || u.RawQuery != "" || u.Fragment != "" {
		return "", fmt.Errorf("invalid proxy URL %q", formatted)
	}
	return formatted, nil
}

// ClientProxyEnv returns the session environment variables for a client's proxy listener.
func ClientProxyEnv(hostPort string) (map[string]string, error) {
	u, err := FormatProxyURL(hostPort)
	if err != nil {
		return nil, err
	}
	return map[string]string{
		"ACF_EGRESS_PROXY": u,
		"HTTP_PROXY":       u,
		"HTTPS_PROXY":      u,
		"NO_PROXY":         "127.0.0.1,localhost",
	}, nil
}

func parseStrictPort(portStr string) (int, error) {
	return parseStrictPortMin(portStr, 1)
}

func parseStrictPortMin(portStr string, minPort int) (int, error) {
	port, err := strconv.Atoi(portStr)
	if err != nil || port < minPort || port > 65535 || strconv.Itoa(port) != portStr {
		return 0, fmt.Errorf("invalid port %q", portStr)
	}
	return port, nil
}

func hasUnsafeChars(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] <= 0x20 || s[i] >= 0x7f {
			return true
		}
	}
	return false
}
