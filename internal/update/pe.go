package update

import (
	"debug/pe"
	"errors"
	"os"
	"runtime"
)

// CheckExecutable verifies that the file is a Windows GUI executable for this
// machine type: "MZ" header, PE32+ (64-bit) optional header, GUI subsystem.
func CheckExecutable(path string) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	var mz [2]byte
	if _, err := f.ReadAt(mz[:], 0); err != nil || string(mz[:]) != "MZ" {
		return errors.New("update: not an executable (no MZ header)")
	}
	p, err := pe.NewFile(f)
	if err != nil {
		return errors.New("update: not a valid PE file")
	}
	defer p.Close()
	want := map[string]uint16{"amd64": pe.IMAGE_FILE_MACHINE_AMD64, "arm64": pe.IMAGE_FILE_MACHINE_ARM64}[runtime.GOARCH]
	if want == 0 || p.Machine != want {
		return errors.New("update: executable is for another processor type")
	}
	oh, ok := p.OptionalHeader.(*pe.OptionalHeader64)
	if !ok {
		return errors.New("update: executable is not 64-bit")
	}
	if oh.Subsystem != pe.IMAGE_SUBSYSTEM_WINDOWS_GUI {
		return errors.New("update: executable is not a Windows GUI program")
	}
	return nil
}
