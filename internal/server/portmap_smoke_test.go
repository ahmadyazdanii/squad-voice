//go:build smoke

package server

import "testing"

// The port mapping tests on real sockets: the silent gateway is a real UDP socket on
// loopback, so PCP and NAT-PMP are really tried (and fail over to UPnP).

func TestSmokePortMappingPermissionNotGivenSendsNothing(t *testing.T) {
	portMappingPermissionNotGivenSendsNothing(t)
}

func TestSmokePortMappingSwitchOnAndOffWhileRunning(t *testing.T) {
	portMappingSwitchOnAndOffWhileRunning(t)
}

func TestSmokePortMappingStopRemovesIt(t *testing.T) { portMappingStopRemovesIt(t) }

func TestSmokePortMappingLostThenRepaired(t *testing.T) { portMappingLostThenRepaired(t) }

func TestSmokePortMappingFailureHasAReasonWithoutAddresses(t *testing.T) {
	portMappingFailureHasAReasonWithoutAddresses(t)
}

func TestSmokePortMappingOffWithLeftoverRemovesIt(t *testing.T) {
	portMappingOffWithLeftoverRemovesIt(t)
}

func TestSmokePortMappingOffIsNotOverwrittenByALateReport(t *testing.T) {
	portMappingOffIsNotOverwrittenByALateReport(t)
}
