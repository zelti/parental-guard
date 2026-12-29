package web

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"reflect"
	"testing"

	"github.com/zelti/parental-guard/internal/adguard"
)

func TestMergeDevices(t *testing.T) {
	clients := adguard.ClientsList{
		Clients: []adguard.PersistentClient{
			{Name: "Tablet", IDs: []string{"192.168.1.20", "fe80::1", "AA-BB-CC-DD-EE-01", "10.0.0.0/24", "mi-client-id"}},
		},
		Auto: []adguard.AutoClient{
			{IP: "192.168.1.20", Name: "auto-tablet"},
			{IP: "192.168.1.30", Name: ""},
			{IP: "no-ip", Name: "x"},
		},
	}
	log := []adguard.QueryLogEntry{
		{Client: "192.168.1.30", ClientInfo: &adguard.ClientInfo{Name: "del-log"}},
		{Client: "192.168.1.40"}, // ClientInfo nil
		{Client: "192.168.1.20", ClientInfo: &adguard.ClientInfo{Name: "otro"}},
	}
	dhcp := adguard.DHCPStatus{Enabled: true,
		Leases:       []adguard.DHCPLease{{MAC: "aa:bb:cc:dd:ee:99", IP: "192.168.1.30", Hostname: "tv-dhcp"}, {IP: "192.168.1.20", MAC: "aa:bb:cc:dd:ee:02"}},
		StaticLeases: []adguard.DHCPLease{{MAC: "basura", IP: "192.168.1.50", Hostname: "fija"}},
	}
	got := mergeDevices(clients, log, dhcp)
	// Orden: por nombre sin importar mayúsculas (luego IP); sin nombre al final.
	want := []knownDevice{
		{IP: "192.168.1.50", Name: "fija"},
		{IP: "192.168.1.20", Name: "Tablet", MAC: "aa:bb:cc:dd:ee:02"},
		{IP: "fe80::1", Name: "Tablet", MAC: "aa:bb:cc:dd:ee:01"},
		{IP: "192.168.1.30", Name: "tv-dhcp", MAC: "aa:bb:cc:dd:ee:99"},
		{IP: "192.168.1.40"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got  %+v\nwant %+v", got, want)
	}
}

func TestMergeDevicesDHCPDisabledIgnored(t *testing.T) {
	dhcp := adguard.DHCPStatus{Enabled: false,
		Leases:       []adguard.DHCPLease{{IP: "10.0.0.1", Hostname: "a"}},
		StaticLeases: []adguard.DHCPLease{{IP: "10.0.0.2", Hostname: "b"}}}
	if got := mergeDevices(adguard.ClientsList{}, nil, dhcp); len(got) != 0 {
		t.Errorf("got %+v", got)
	}
}

func TestLoadKnownDevices(t *testing.T) {
	log := []adguard.QueryLogEntry{{Client: "10.0.0.5", ClientInfo: &adguard.ClientInfo{Name: "pc"}}}
	srv := &Server{logger: slog.New(slog.NewTextHandler(io.Discard, nil))}

	srv.devices = fakeDevices{log: log, errDHCP: errors.New("x")}
	if d, warn := srv.loadKnownDevices(context.Background()); warn != "" || len(d) != 1 {
		t.Errorf("fallo parcial: %v %q", d, warn)
	}
	srv.devices = fakeDevices{log: log, errClients: errors.New("x"), errLog: nil}
	if d, warn := srv.loadKnownDevices(context.Background()); warn == "" || len(d) != 1 || d[0].Name != "pc" {
		t.Errorf("Clients caído: %v %q", d, warn)
	}
	srv.devices = fakeDevices{log: log, errLog: errors.New("x")}
	if d, warn := srv.loadKnownDevices(context.Background()); warn != "" || len(d) != 0 {
		t.Errorf("querylog caído: %v %q", d, warn)
	}
	srv.devices = nil
	if d, warn := srv.loadKnownDevices(context.Background()); warn == "" || len(d) != 0 {
		t.Errorf("sin directorio: %v %q", d, warn)
	}
}
