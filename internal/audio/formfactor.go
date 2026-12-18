package audio

// FormFactor is the kind of an audio endpoint, as Windows reports it
// (EndpointFormFactor).
type FormFactor int

// The values of EndpointFormFactor that matter here.
const (
	FormFactorRemote     FormFactor = 0
	FormFactorSpeakers   FormFactor = 1
	FormFactorLineLevel  FormFactor = 2
	FormFactorHeadphones FormFactor = 3
	FormFactorMicrophone FormFactor = 4
	FormFactorHeadset    FormFactor = 5
	FormFactorHandset    FormFactor = 6
	FormFactorDigital    FormFactor = 7
	FormFactorSPDIF      FormFactor = 8
	FormFactorHDMI       FormFactor = 9
	FormFactorUnknown    FormFactor = 10
)

// Worn reports whether sound from the endpoint goes into the ears and cannot
// reach the microphone: headphones and headsets. Everything else, including
// the endpoints that report nothing useful, may be a loudspeaker.
func (f FormFactor) Worn() bool { return f == FormFactorHeadphones || f == FormFactorHeadset }
