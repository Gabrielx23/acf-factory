//go:build security

package security

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"testing"
	"time"

	"github.com/Gabrielx23/acf-factory/internal/runtime"
)

func engineGet(t *testing.T, sock, path string, dst any) int {
	t.Helper()
	tr := &http.Transport{
		DisableKeepAlives: true,
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return (&net.Dialer{Timeout: 2 * time.Second}).DialContext(ctx, "unix", sock)
		},
	}
	resp, err := (&http.Client{Transport: tr, Timeout: 10 * time.Second}).Get("http://docker" + path)
	if err != nil {
		t.Fatalf("GET %s: %v", path, err)
	}
	defer resp.Body.Close()
	if dst != nil && resp.StatusCode == http.StatusOK {
		if err := json.NewDecoder(resp.Body).Decode(dst); err != nil {
			t.Fatalf("decode %s: %v", path, err)
		}
	}
	return resp.StatusCode
}

func TestT05PerClientResourcesRealEngine(t *testing.T) {
	ctx := context.Background()
	info, err := runtime.DiscoverEngine(ctx, runtime.DiscoverOptions{})
	if err != nil {
		t.Skipf("no supported container engine available: %v", err)
	}
	cli, err := runtime.NewEngineClient(info)
	if err != nil {
		t.Fatalf("NewEngineClient: %v", err)
	}
	ids := []string{"t05-a", "t05-b"}
	t.Cleanup(func() {
		for _, id := range ids {
			_ = cli.RemoveClientResources(context.Background(), id, runtime.RemoveOptions{IncludeLoginVolumes: true})
		}
	})
	for _, id := range ids {
		_ = cli.RemoveClientResources(ctx, id, runtime.RemoveOptions{IncludeLoginVolumes: true})
	}
	resA, err := cli.EnsureClientResources(ctx, runtime.ClientResourceSpec{ClientID: "t05-a", Overlays: []string{"node-modules"}})
	if err != nil {
		t.Fatalf("EnsureClientResources(t05-a): %v", err)
	}
	resA2, err := cli.EnsureClientResources(ctx, runtime.ClientResourceSpec{ClientID: "t05-a", Overlays: []string{"node-modules"}})
	if err != nil || resA2.NetworkID != resA.NetworkID || resA2.CacheVolume != resA.CacheVolume {
		t.Fatalf("idempotency failed: resA=%+v resA2=%+v err=%v", resA, resA2, err)
	}
	resB, err := cli.EnsureClientResources(ctx, runtime.ClientResourceSpec{ClientID: "t05-b", Overlays: []string{"node-modules"}})
	if err != nil {
		t.Fatalf("EnsureClientResources(t05-b): %v", err)
	}
	if resA.NetworkID == resB.NetworkID || resA.CacheVolume == resB.CacheVolume ||
		resA.Overlays["node-modules"] == resB.Overlays["node-modules"] ||
		resA.LoginVolumes["claude"] == resB.LoginVolumes["claude"] || resA.LoginVolumes["agy"] == resB.LoginVolumes["agy"] {
		t.Fatalf("clients share resources unexpectedly: A=%+v B=%+v", resA, resB)
	}
	for _, res := range []runtime.ClientResources{resA, resB} {
		var netInfo struct {
			Internal, EnableIPv6 bool
			Labels               map[string]string
		}
		if code := engineGet(t, info.SocketPath, "/networks/"+res.NetworkName, &netInfo); code != http.StatusOK || !netInfo.Internal || netInfo.EnableIPv6 || netInfo.Labels[runtime.LabelClient] != res.ClientID {
			t.Fatalf("network %s unsafe: code=%d %+v", res.NetworkName, code, netInfo)
		}
		for _, v := range []string{res.CacheVolume, res.Overlays["node-modules"], res.LoginVolumes["claude"], res.LoginVolumes["agy"]} {
			var vol struct{ Labels map[string]string }
			if code := engineGet(t, info.SocketPath, "/volumes/"+v, &vol); code != http.StatusOK || vol.Labels[runtime.LabelManaged] != "true" || vol.Labels[runtime.LabelClient] != res.ClientID {
				t.Fatalf("volume %s missing or bad labels: code=%d %+v", v, code, vol)
			}
		}
	}
	for _, res := range []runtime.ClientResources{resA, resB} {
		if err := cli.RemoveClientResources(ctx, res.ClientID, runtime.RemoveOptions{IncludeLoginVolumes: false}); err != nil {
			t.Fatalf("RemoveClientResources(%s, keep logins): %v", res.ClientID, err)
		}
		if code := engineGet(t, info.SocketPath, "/volumes/"+res.LoginVolumes["claude"], nil); code != http.StatusOK {
			t.Fatalf("login volume %s removed when IncludeLoginVolumes=false: HTTP %d", res.LoginVolumes["claude"], code)
		}
		if err := cli.RemoveClientResources(ctx, res.ClientID, runtime.RemoveOptions{IncludeLoginVolumes: true}); err != nil {
			t.Fatalf("RemoveClientResources(%s): %v", res.ClientID, err)
		}
		if code := engineGet(t, info.SocketPath, "/networks/"+res.NetworkName, nil); code != http.StatusNotFound {
			t.Fatalf("leftover network %s: HTTP %d", res.NetworkName, code)
		}
		for _, v := range []string{res.CacheVolume, res.Overlays["node-modules"], res.LoginVolumes["claude"], res.LoginVolumes["agy"]} {
			if code := engineGet(t, info.SocketPath, "/volumes/"+v, nil); code != http.StatusNotFound {
				t.Fatalf("leftover volume %s: HTTP %d", v, code)
			}
		}
	}
}
