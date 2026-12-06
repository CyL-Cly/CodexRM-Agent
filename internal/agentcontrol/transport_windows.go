package agentcontrol

import (
	"context"
	"errors"
	"fmt"
	"net"

	"github.com/Microsoft/go-winio"
	"golang.org/x/sys/windows"
)

func pipeIdentity(path string) (string, *windows.SID, error) {
	id, err := configID(path, true)
	if err != nil {
		return "", nil, err
	}
	u, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		return "", nil, err
	}
	return fmt.Sprintf(`\\.\pipe\CodexRM-control-v1-%s-%s`, u.User.Sid, id), u.User.Sid, nil
}

func listen(configPath string) (net.Listener, error) {
	name, sid, err := pipeIdentity(configPath)
	if err != nil {
		return nil, err
	}
	return winio.ListenPipe(name, &winio.PipeConfig{
		SecurityDescriptor: fmt.Sprintf("O:%sD:P(A;;GA;;;%s)", sid, sid),
	})
}

func dial(ctx context.Context, configPath string) (net.Conn, error) {
	name, sid, err := pipeIdentity(configPath)
	if err != nil {
		return nil, err
	}
	conn, err := winio.DialPipeContext(ctx, name)
	if err != nil {
		return nil, err
	}
	if err := checkOwner(conn, sid); err != nil {
		_ = conn.Close()
		return nil, err
	}
	return conn, nil
}

func checkOwner(conn net.Conn, sid *windows.SID) error {
	file, ok := conn.(interface{ Fd() uintptr })
	if !ok {
		return errors.New("cannot verify Agent control pipe owner")
	}
	sd, err := windows.GetSecurityInfo(windows.Handle(file.Fd()), windows.SE_FILE_OBJECT, windows.OWNER_SECURITY_INFORMATION)
	if err != nil {
		return err
	}
	owner, _, err := sd.Owner()
	if err != nil {
		return err
	}
	if owner == nil || !owner.Equals(sid) {
		return errors.New("unexpected Agent control pipe owner")
	}
	return nil
}
