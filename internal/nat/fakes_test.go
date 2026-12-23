package nat

import (
	"context"
	"encoding/binary"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/huin/goupnp"
	"github.com/huin/goupnp/dcps/internetgateway1"
	"github.com/huin/goupnp/soap"

	"squadvoice/internal/memnet"
	"squadvoice/internal/udpsock"
)

// Everything here is a fake in memory: no test that uses these talks to a real
// router or gateway, or opens a socket, so they run inside synctest bubbles.

type fakeMapping struct {
	internalPort uint16
	client       string
	desc         string
	lease        uint32
}

// fakeIGD is a UPnP gateway: real SOAP over an httptest server.
type fakeIGD struct {
	url *url.URL

	mu       sync.Mutex
	maps     map[uint16]fakeMapping
	extIP    string
	onlyPerm bool // answer 725 to any lease but 0
	noQuery  bool // GetSpecificPortMappingEntry is not supported (error 401)
	failAll  int  // fault code for every Add (0: none)
	down     bool // answer nothing useful (HTTP 503) to everything
	adds     []uint32
	deletes  int
	onAdd    func() // called with the lock released, before an add is handled
}

func newFakeIGD(t *testing.T) *fakeIGD {
	f := &fakeIGD{maps: map[uint16]fakeMapping{}, extIP: "203.0.113.7"}
	f.url, _ = url.Parse("http://192.168.1.1:5000/ctl")
	return f
}

// RoundTrip hands a SOAP request to the fake without a connection.
func (f *fakeIGD) RoundTrip(r *http.Request) (*http.Response, error) {
	if err := r.Context().Err(); err != nil {
		return nil, err
	}
	in := r.Clone(r.Context())
	in.Header = http.Header{} // a server reads the names in canonical form
	for k, v := range r.Header {
		in.Header[http.CanonicalHeaderKey(k)] = v
	}
	w := httptest.NewRecorder()
	f.serve(w, in)
	return w.Result(), nil
}

var argRe = regexp.MustCompile(`<(New\w+)>([^<]*)</New\w+>`)

const svcType = "urn:schemas-upnp-org:service:WANIPConnection:1"

func fault(w http.ResponseWriter, code int) {
	w.WriteHeader(500)
	fmt.Fprintf(w, `<?xml version="1.0"?><s:Envelope xmlns:s="http://schemas.xmlsoap.org/soap/envelope/" s:encodingStyle="http://schemas.xmlsoap.org/soap/encoding/"><s:Body><s:Fault><faultcode>s:Client</faultcode><faultstring>UPnPError</faultstring><detail><UPnPError xmlns="urn:schemas-upnp-org:control-1-0"><errorCode>%d</errorCode><errorDescription>x</errorDescription></UPnPError></detail></s:Fault></s:Body></s:Envelope>`, code)
}

func reply(w http.ResponseWriter, action, body string) {
	fmt.Fprintf(w, `<?xml version="1.0"?><s:Envelope xmlns:s="http://schemas.xmlsoap.org/soap/envelope/" s:encodingStyle="http://schemas.xmlsoap.org/soap/encoding/"><s:Body><u:%sResponse xmlns:u="%s">%s</u:%sResponse></s:Body></s:Envelope>`, action, svcType, body, action)
}

func (f *fakeIGD) serve(w http.ResponseWriter, r *http.Request) {
	raw, _ := io.ReadAll(r.Body)
	act := r.Header.Get("SOAPAction")
	act = strings.Trim(act[strings.LastIndex(act, "#")+1:], `"`)
	args := map[string]string{}
	for _, m := range argRe.FindAllStringSubmatch(string(raw), -1) {
		args[m[1]] = m[2]
	}
	port64, _ := strconv.ParseUint(args["NewExternalPort"], 10, 16)
	port := uint16(port64)
	if act == "AddPortMapping" && f.onAdd != nil {
		f.onAdd()
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.down {
		w.WriteHeader(503)
		return
	}
	switch act {
	case "GetExternalIPAddress":
		reply(w, act, "<NewExternalIPAddress>"+f.extIP+"</NewExternalIPAddress>")
	case "GetSpecificPortMappingEntry":
		if f.noQuery {
			fault(w, 401)
			return
		}
		m, ok := f.maps[port]
		if !ok {
			fault(w, 714)
			return
		}
		reply(w, act, fmt.Sprintf("<NewInternalPort>%d</NewInternalPort><NewInternalClient>%s</NewInternalClient><NewEnabled>1</NewEnabled><NewPortMappingDescription>%s</NewPortMappingDescription><NewLeaseDuration>%d</NewLeaseDuration>",
			m.internalPort, m.client, m.desc, m.lease))
	case "AddPortMapping":
		lease, _ := strconv.ParseUint(args["NewLeaseDuration"], 10, 32)
		f.adds = append(f.adds, uint32(lease))
		if f.failAll != 0 {
			fault(w, f.failAll)
			return
		}
		if f.onlyPerm && lease != 0 {
			fault(w, 725)
			return
		}
		ip, _ := strconv.ParseUint(args["NewInternalPort"], 10, 16)
		if m, ok := f.maps[port]; ok && (m.client != args["NewInternalClient"] || m.internalPort != uint16(ip)) {
			fault(w, 718)
			return
		}
		f.maps[port] = fakeMapping{uint16(ip), args["NewInternalClient"], args["NewPortMappingDescription"], uint32(lease)}
		reply(w, act, "")
	case "DeletePortMapping":
		f.deletes++
		if _, ok := f.maps[port]; !ok {
			fault(w, 714)
			return
		}
		delete(f.maps, port)
		reply(w, act, "")
	default:
		fault(w, 401)
	}
}

func (f *fakeIGD) client(local string) IGDClient {
	sc := goupnp.ServiceClient{
		SOAPClient: soap.NewSOAPClient(*f.url),
		Location:   f.url,
		Service:    &goupnp.Service{ServiceType: svcType},
	}
	sc.SOAPClient.HTTPClient = http.Client{Transport: f}
	return IGDClient{IGD: &internetgateway1.WANIPConnection1{ServiceClient: sc},
		Local: netip.MustParseAddr(local), Key: f.url.String() + "|" + svcType}
}

func (f *fakeIGD) mapping(port uint16) (fakeMapping, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	m, ok := f.maps[port]
	return m, ok
}

func (f *fakeIGD) set(port uint16, m fakeMapping) {
	f.mu.Lock()
	f.maps[port] = m
	f.mu.Unlock()
}

func (f *fakeIGD) count() (adds []uint32, deletes int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]uint32(nil), f.adds...), f.deletes
}

// fakeGW is a PCP / NAT-PMP gateway on an in-memory loopback UDP port.
type fakeGW struct {
	t    *testing.T
	host *memnet.Host
	conn udpsock.PacketConn
	ap   netip.AddrPort

	mu       sync.Mutex
	mode     string // "pcp", "natpmp" (PCP answered in NAT-PMP format), "unsupp" (PCP UNSUPP_VERSION), "silent"
	packets  int
	maps     map[uint16]uint16 // internal port -> external port (NAT-PMP)
	pcp      map[[12]byte]uint16
	lifetime uint32 // granted lifetime (0: as requested)
	extIP    netip.Addr
	assign   uint16 // external port to give instead of the suggested one (0: suggested)
	noise    bool   // send a spoofed answer from another port, and one with a wrong nonce, first
	lastReq  [][]byte
	removed  int
	refuse   byte // PCP result code to answer (0: success)
}

func newFakeGW(t *testing.T, mode string) *fakeGW {
	g := &fakeGW{t: t, host: memnet.New(1).Host(netip.MustParseAddr("10.0.0.1")), mode: mode,
		maps: map[uint16]uint16{}, pcp: map[[12]byte]uint16{}, extIP: netip.MustParseAddr("203.0.113.7")}
	g.conn = g.listen()
	g.ap = g.conn.LocalAddrPort()
	t.Cleanup(func() { g.conn.Close() })
	go g.loop()
	return g
}

func (g *fakeGW) listen() udpsock.PacketConn {
	c, err := g.host.Listen("udp4", netip.MustParseAddrPort("127.0.0.1:0"))
	if err != nil {
		g.t.Fatal(err)
	}
	return c
}

func (g *fakeGW) gateway() Gateway {
	return Gateway{Addr: g.ap.Addr(), Port: g.ap.Port(), Local: netip.MustParseAddr("127.0.0.1"), Network: g.host}
}

func (g *fakeGW) packetCount() int {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.packets
}

func (g *fakeGW) loop() {
	buf := make([]byte, 2000)
	for {
		n, from, err := g.conn.ReadFromUDPAddrPort(buf)
		if err != nil {
			return
		}
		req := append([]byte(nil), buf[:n]...)
		g.mu.Lock()
		g.packets++
		g.lastReq = append(g.lastReq, req)
		mode := g.mode
		g.mu.Unlock()
		var resp []byte
		switch {
		case mode == "silent":
		case len(req) >= 2 && req[0] == 2:
			resp = g.pcpReply(req, mode)
		case len(req) >= 2 && req[0] == 0:
			if mode == "pcp" { // a PCP-only gateway ignores NAT-PMP
				break
			}
			resp = g.pmpReply(req)
		}
		if resp == nil {
			continue
		}
		g.mu.Lock()
		noise := g.noise
		g.mu.Unlock()
		if noise {
			// From another port: must be ignored.
			spoof := g.listen()
			bad := append([]byte(nil), resp...)
			if len(bad) >= 44 {
				binary.BigEndian.PutUint16(bad[42:], 6666)
			}
			spoof.WriteToUDPAddrPort(bad, from)
			spoof.Close()
			// From the right port with a wrong nonce: must be ignored.
			wrong := append([]byte(nil), resp...)
			if len(wrong) >= 36 && wrong[0] == 2 {
				wrong[30] ^= 0xff
				g.conn.WriteToUDPAddrPort(wrong, from)
			}
		}
		g.conn.WriteToUDPAddrPort(resp, from)
	}
}

func (g *fakeGW) pcpReply(req []byte, mode string) []byte {
	if mode == "natpmp" {
		return []byte{0, 0x81, 0, 1, 0, 0, 0, 0} // NAT-PMP format, result 1
	}
	if mode == "unsupp" {
		r := make([]byte, 24)
		r[0], r[1], r[3] = 2, 0x81, 1
		return r
	}
	if len(req) != 60 {
		return nil
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	var nonce [12]byte
	copy(nonce[:], req[24:36])
	life := binary.BigEndian.Uint32(req[4:])
	internal := binary.BigEndian.Uint16(req[40:])
	sugg := binary.BigEndian.Uint16(req[42:])
	ext := sugg
	if g.assign != 0 {
		ext = g.assign
	}
	if ext == 0 {
		ext = internal
	}
	r := make([]byte, 60)
	r[0], r[1] = 2, 0x81
	r[3] = g.refuse
	if life == 0 {
		delete(g.pcp, nonce)
		g.removed++
	} else if g.refuse == 0 {
		g.pcp[nonce] = ext
	}
	if g.lifetime != 0 && life != 0 {
		life = g.lifetime
	}
	binary.BigEndian.PutUint32(r[4:], life)
	binary.BigEndian.PutUint32(r[8:], 1000)
	copy(r[24:36], nonce[:])
	r[36] = 17
	binary.BigEndian.PutUint16(r[40:], internal)
	binary.BigEndian.PutUint16(r[42:], ext)
	ip := v4in6(g.extIP)
	copy(r[44:], ip[:])
	return r
}

func (g *fakeGW) pmpReply(req []byte) []byte {
	g.mu.Lock()
	defer g.mu.Unlock()
	switch req[1] {
	case 0:
		r := make([]byte, 12)
		r[1] = 128
		binary.BigEndian.PutUint32(r[4:], 1000)
		a := g.extIP.As4()
		copy(r[8:], a[:])
		return r
	case 1:
		if len(req) != 12 {
			return nil
		}
		internal := binary.BigEndian.Uint16(req[4:])
		sugg := binary.BigEndian.Uint16(req[6:])
		life := binary.BigEndian.Uint32(req[8:])
		r := make([]byte, 16)
		r[1] = 129
		binary.BigEndian.PutUint16(r[8:], internal)
		if life == 0 {
			delete(g.maps, internal)
			g.removed++
			return r
		}
		ext := sugg
		if g.assign != 0 {
			ext = g.assign
		}
		g.maps[internal] = ext
		if g.lifetime != 0 {
			life = g.lifetime
		}
		binary.BigEndian.PutUint16(r[10:], ext)
		binary.BigEndian.PutUint32(r[12:], life)
		return r
	}
	return nil
}

func (g *fakeGW) pcpMaps() map[[12]byte]uint16 {
	g.mu.Lock()
	defer g.mu.Unlock()
	out := map[[12]byte]uint16{}
	for k, v := range g.pcp {
		out[k] = v
	}
	return out
}

func (g *fakeGW) pmpMaps() map[uint16]uint16 {
	g.mu.Lock()
	defer g.mu.Unlock()
	out := map[uint16]uint16{}
	for k, v := range g.maps {
		out[k] = v
	}
	return out
}

func (g *fakeGW) setMode(m string) {
	g.mu.Lock()
	g.mode = m
	g.mu.Unlock()
}

// testCfg is a MapConfig with the product's timings that can only reach the
// fakes it is given.
func testCfg(t *testing.T, gw *fakeGW, igd *fakeIGD) MapConfig {
	t.Helper()
	cfg := MapConfig{
		StorePath:  filepath.Join(t.TempDir(), "portmap.json"),
		Gateway:    func() (Gateway, error) { return Gateway{}, ErrNoDefaultGateway },
		UPnPSearch: func(context.Context) []IGDClient { return nil },
		LocalAddrs: func() []netip.Addr { return []netip.Addr{netip.MustParseAddr("127.0.0.1")} },
	}
	if gw != nil {
		cfg.Gateway = func() (Gateway, error) { return gw.gateway(), nil }
	}
	if igd != nil {
		c := igd.client("127.0.0.1")
		cfg.UPnPSearch = func(context.Context) []IGDClient { return []IGDClient{c} }
	}
	return cfg
}

func readStore(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	return string(b)
}
