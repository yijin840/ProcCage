package mihomo

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"unsafe"

	"ProcCage/internal/winexec"
	"golang.org/x/sys/windows"
)

// DedicatedCore owns one core process. Its state never asserts network or WFP
// protection; those must be verified separately before starting an application.
type DedicatedCore struct {
	mu   sync.Mutex
	cmd  *exec.Cmd
	done chan struct{}
	job  windows.Handle
	dir  string
	err  error
}

// ProcessState reports process ownership only. It does not imply that the
// listener, selected outbound or the application firewall are healthy.
func (d *DedicatedCore) ProcessState() (running bool, pid int) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.cmd == nil {
		return false, 0
	}
	return true, d.cmd.Process.Pid
}

// Done reports when the currently owned core has exited and its private
// directory cleanup has finished. It is nil while no core is owned.
func (d *DedicatedCore) Done() <-chan struct{} {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.cmd == nil {
		return nil
	}
	return d.done
}

// Start creates a private configuration for a single selected outbound and
// starts the specified core. The interface is mandatory: an unbound outbound
// may be captured by the user's existing TUN. The caller must verify the
// resulting network path and protect the target application independently.
func (d *DedicatedCore) Start(core string, source []byte, node string, port int, iface string) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.cmd != nil {
		return errors.New("专用核心已经运行")
	}
	if iface == "" {
		return errors.New("未指定物理网络接口")
	}
	core, err := filepath.Abs(core)
	if err != nil {
		return errors.New("专用核心路径无效")
	}
	info, err := os.Stat(core)
	if err != nil || !info.Mode().IsRegular() {
		return errors.New("专用核心不可用")
	}
	config, err := StandaloneConfigForInterface(source, node, port, iface)
	if err != nil {
		return err
	}
	return d.startConfigLocked(core, config)
}

// StartConfig launches the core with a pre-built configuration in a private
// temporary directory protected by a kill-on-close Job Object.
func (d *DedicatedCore) StartConfig(core string, config []byte) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.cmd != nil {
		return errors.New("专用核心已经运行")
	}
	core, err := filepath.Abs(core)
	if err != nil {
		return errors.New("专用核心路径无效")
	}
	info, err := os.Stat(core)
	if err != nil || !info.Mode().IsRegular() {
		return errors.New("专用核心不可用")
	}
	return d.startConfigLocked(core, config)
}

func (d *DedicatedCore) startConfigLocked(core string, config []byte) error {
	dir, err := privateRuntimeDir()
	if err != nil {
		return fmt.Errorf("无法创建私有运行目录: %w", err)
	}
	configPath := filepath.Join(dir, "config.yaml")
	if err = os.WriteFile(configPath, config, 0600); err != nil {
		return errors.Join(errors.New("无法写入专用配置"), cleanupRuntimeDir(dir))
	}
	job, err := killOnCloseJob()
	if err != nil {
		return errors.Join(fmt.Errorf("无法创建核心进程保护: %w", err), cleanupRuntimeDir(dir))
	}
	cmd := winexec.Command(core, "-d", dir, "-f", configPath)
	if err = cmd.Start(); err != nil {
		windows.CloseHandle(job)
		return errors.Join(fmt.Errorf("无法启动专用核心: %w", err), cleanupRuntimeDir(dir))
	}
	proc, err := windows.OpenProcess(windows.PROCESS_SET_QUOTA|windows.PROCESS_TERMINATE, false, uint32(cmd.Process.Pid))
	if err == nil {
		err = windows.AssignProcessToJobObject(job, proc)
		windows.CloseHandle(proc)
	}
	if err != nil {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		windows.CloseHandle(job)
		return errors.Join(fmt.Errorf("无法绑定专用核心生命周期: %w", err), cleanupRuntimeDir(dir))
	}
	d.cmd, d.job, d.dir, d.done, d.err = cmd, job, dir, make(chan struct{}), nil
	done := d.done
	go func() {
		err := cmd.Wait()
		windows.CloseHandle(job)
		removeErr := os.RemoveAll(dir)
		d.mu.Lock()
		if removeErr != nil {
			d.err = fmt.Errorf("清理专用配置失败: %w", removeErr)
		} else {
			d.err = err
		}
		d.cmd, d.job, d.dir = nil, 0, ""
		close(done)
		d.mu.Unlock()
	}()
	return nil
}

func cleanupRuntimeDir(dir string) error {
	if err := os.RemoveAll(dir); err != nil {
		return fmt.Errorf("清理专用配置失败: %w", err)
	}
	return nil
}

// Stop terminates only the child process started by this instance and waits
// for its private working directory to be removed.
func (d *DedicatedCore) Stop() error {
	d.mu.Lock()
	if d.cmd == nil {
		err := d.err
		d.mu.Unlock()
		if isExitError(err) {
			return nil
		}
		return err
	}
	cmd, done := d.cmd, d.done
	_ = cmd.Process.Kill()
	d.mu.Unlock()
	<-done
	d.mu.Lock()
	defer d.mu.Unlock()
	// A killed process normally returns a non-zero exit status. Only a cleanup
	// error is actionable here; callers still have to retain network guards.
	if d.err != nil && !isExitError(d.err) {
		return d.err
	}
	return nil
}

func isExitError(err error) bool { var e *exec.ExitError; return errors.As(err, &e) }

func killOnCloseJob() (windows.Handle, error) {
	job, err := windows.CreateJobObject(nil, nil)
	if err != nil {
		return 0, err
	}
	info := windows.JOBOBJECT_EXTENDED_LIMIT_INFORMATION{}
	info.BasicLimitInformation.LimitFlags = windows.JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE
	_, err = windows.SetInformationJobObject(job, windows.JobObjectExtendedLimitInformation, uintptr(unsafe.Pointer(&info)), uint32(unsafe.Sizeof(info)))
	if err != nil {
		windows.CloseHandle(job)
		return 0, err
	}
	return job, nil
}

func privateRuntimeDir() (string, error) {
	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		return "", err
	}
	sd, err := windows.SecurityDescriptorFromString("D:P(A;OICI;FA;;;SY)(A;OICI;FA;;;BA)(A;OICI;FA;;;" + user.User.Sid.String() + ")")
	if err != nil {
		return "", err
	}
	sa := windows.SecurityAttributes{Length: uint32(unsafe.Sizeof(windows.SecurityAttributes{})), SecurityDescriptor: sd}
	var random [16]byte
	if _, err = rand.Read(random[:]); err != nil {
		return "", err
	}
	dir := filepath.Join(os.TempDir(), "proccage-"+hex.EncodeToString(random[:]))
	p, err := windows.UTF16PtrFromString(dir)
	if err != nil {
		return "", err
	}
	if err = windows.CreateDirectory(p, &sa); err != nil {
		return "", err
	}
	return dir, nil
}
