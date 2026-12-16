//go:build !windows

package nat

// SystemGateway is only implemented on Windows; elsewhere PCP and NAT-PMP are
// not tried and UPnP is used alone.
func SystemGateway() (Gateway, error) { return Gateway{}, ErrNoDefaultGateway }
