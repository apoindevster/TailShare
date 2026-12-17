package share

import (
	"crypto/sha256"
	"fmt"
	"net"
	"time"

	"github.com/tailscale/go-winio"
	"golang.org/x/sys/windows"
)

func pipeAddress(p Paths, sid *windows.SID) string {
	sum := sha256.Sum256([]byte(p.Runtime))
	return fmt.Sprintf(`\\.\pipe\TailShare-%s-%x`, sid.String(), sum[:12])
}

func listenLocal(p Paths) (net.Listener, error) {
	sid, err := userSID()
	if err != nil {
		return nil, err
	}
	// go-winio creates the first instance exclusively and rejects remote clients.
	return winio.ListenPipe(pipeAddress(p, sid), &winio.PipeConfig{
		SecurityDescriptor: "O:" + sid.String() + "D:P(A;;GA;;;" + sid.String() + ")",
	})
}
func dialLocal(p Paths) (net.Conn, error) {
	sid, err := userSID()
	if err != nil {
		return nil, err
	}
	timeout := time.Second
	return winio.DialPipe(pipeAddress(p, sid), &timeout)
}

// The DACL checks connecting clients. Verify ownership on the connected
// handle before sending any request, even if another user squatted the name.
func sameUser(c net.Conn) bool {
	pipe, ok := c.(interface{ Fd() uintptr })
	if !ok {
		return false
	}
	sid, err := userSID()
	if err != nil {
		return false
	}
	sd, err := windows.GetSecurityInfo(windows.Handle(pipe.Fd()), windows.SE_KERNEL_OBJECT, windows.OWNER_SECURITY_INFORMATION)
	if err != nil {
		return false
	}
	owner, _, err := sd.Owner()
	return err == nil && owner != nil && owner.Equals(sid)
}
