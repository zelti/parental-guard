package web

import (
	"context"
	"net"
	"net/netip"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/zelti/parental-guard/internal/adguard"
)

const (
	devicesTimeout  = 3 * time.Second
	queryLogSample  = 500
	devicesWarnText = "No se pudo cargar la lista de equipos de AdGuard; puedes agregar IPs a mano."
	nameSourceCount = 4
	srcClient       = 0 // prioridad del nombre: cliente persistente > detectado > DHCP > querylog
	srcAuto         = 1
	srcDHCP         = 2
	srcQueryLog     = 3
)

// DeviceDirectory entrega los equipos que conoce AdGuard (lo implementa *adguard.Client). Solo lectura.
type DeviceDirectory interface {
	Clients(ctx context.Context) (adguard.ClientsList, error)
	DHCPStatus(ctx context.Context) (adguard.DHCPStatus, error)
	QueryLog(ctx context.Context, p adguard.QueryLogParams) (adguard.QueryLogPage, error)
}

// WithDevices inyecta el directorio de equipos del buscador del paso 3 del asistente.
func WithDevices(d DeviceDirectory) Option {
	return func(s *Server) { s.devices = d }
}

// knownDevice es un equipo sugerido en el buscador del paso 3.
type knownDevice struct {
	IP   string
	Name string
	MAC  string
}

// loadKnownDevices junta los equipos conocidos de AdGuard. Devuelve también un aviso (vacío si todo fue bien).
func (s *Server) loadKnownDevices(ctx context.Context) ([]knownDevice, string) {
	if s.devices == nil {
		return nil, devicesWarnText
	}
	ctx, cancel := context.WithTimeout(ctx, devicesTimeout)
	defer cancel()

	var (
		clients            adguard.ClientsList
		page               adguard.QueryLogPage
		dhcp               adguard.DHCPStatus
		errC, errQ, errDHC error
		wg                 sync.WaitGroup
	)
	wg.Add(3)
	go func() { defer wg.Done(); clients, errC = s.devices.Clients(ctx) }()
	go func() {
		defer wg.Done()
		page, errQ = s.devices.QueryLog(ctx, adguard.QueryLogParams{Limit: queryLogSample})
	}()
	go func() { defer wg.Done(); dhcp, errDHC = s.devices.DHCPStatus(ctx) }()
	wg.Wait()

	warn := ""
	if errC != nil {
		s.logger.Warn("no se pudieron leer los clientes de AdGuard", "error", errC)
		warn = devicesWarnText
		clients = adguard.ClientsList{}
	}
	if errQ != nil {
		s.logger.Warn("no se pudo leer el querylog para sugerir equipos", "error", errQ)
		page = adguard.QueryLogPage{}
	}
	if errDHC != nil {
		s.logger.Warn("no se pudo leer el estado de DHCP de AdGuard", "error", errDHC)
		dhcp = adguard.DHCPStatus{}
	}
	return mergeDevices(clients, page.Data, dhcp), warn
}

// mergeDevices une las fuentes por IP. Nombre: gana la fuente de mayor prioridad con nombre no vacío.
func mergeDevices(clients adguard.ClientsList, log []adguard.QueryLogEntry, dhcp adguard.DHCPStatus) []knownDevice {
	type entry struct {
		names [nameSourceCount]string
		macs  [2]string // 0: DHCP, 1: cliente persistente
	}
	byIP := map[string]*entry{}
	get := func(raw string) *entry {
		addr, err := netip.ParseAddr(strings.TrimSpace(raw))
		if err != nil {
			return nil
		}
		key := addr.String()
		if byIP[key] == nil {
			byIP[key] = &entry{}
		}
		return byIP[key]
	}
	setName := func(e *entry, src int, name string) {
		if e != nil && e.names[src] == "" {
			e.names[src] = strings.TrimSpace(name)
		}
	}

	for _, c := range clients.Clients {
		var mac string
		var ips []*entry
		for _, id := range c.IDs {
			if hw, err := net.ParseMAC(id); err == nil {
				mac = hw.String()
			} else if e := get(id); e != nil {
				ips = append(ips, e)
			}
		}
		for _, e := range ips {
			setName(e, srcClient, c.Name)
			if e.macs[1] == "" {
				e.macs[1] = mac
			}
		}
	}
	for _, a := range clients.Auto {
		setName(get(a.IP), srcAuto, a.Name)
	}
	if dhcp.Enabled {
		for _, l := range append(append([]adguard.DHCPLease{}, dhcp.Leases...), dhcp.StaticLeases...) {
			e := get(l.IP)
			if e == nil {
				continue
			}
			setName(e, srcDHCP, l.Hostname)
			if e.macs[0] == "" {
				if hw, err := net.ParseMAC(l.MAC); err == nil {
					e.macs[0] = hw.String()
				}
			}
		}
	}
	for _, q := range log {
		e := get(q.Client)
		if e == nil {
			continue
		}
		if q.ClientInfo != nil {
			setName(e, srcQueryLog, q.ClientInfo.Name)
		}
	}

	out := make([]knownDevice, 0, len(byIP))
	for ip, e := range byIP {
		d := knownDevice{IP: ip}
		for _, n := range e.names {
			if n != "" {
				d.Name = n
				break
			}
		}
		d.MAC = e.macs[0]
		if d.MAC == "" {
			d.MAC = e.macs[1]
		}
		out = append(out, d)
	}
	sort.Slice(out, func(i, j int) bool {
		a, b := out[i], out[j]
		if (a.Name == "") != (b.Name == "") {
			return a.Name != ""
		}
		if an, bn := strings.ToLower(a.Name), strings.ToLower(b.Name); an != bn {
			return an < bn
		}
		return netip.MustParseAddr(a.IP).Less(netip.MustParseAddr(b.IP))
	})
	return out
}
