package update

import (
	"bufio"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/bestruirui/octopus/internal/conf"
	"github.com/bestruirui/octopus/internal/utils/log"
	"github.com/bestruirui/octopus/internal/utils/shutdown"
)

var (
	updateMu   sync.Mutex
	restarting atomic.Bool
	tmpNonce   atomic.Uint64

	applyBinary = defaultApplyBinary
	restartApp  = func(execPath string) { go restartExecutable(execPath) }
)

func UpdateCore() error {
	if restarting.Load() {
		return fmt.Errorf("update completed, server is restarting")
	}
	if !updateMu.TryLock() {
		return fmt.Errorf("update already in progress")
	}
	defer updateMu.Unlock()

	log.Infof("start update core")
	if !AutoUpdateSupported() {
		err := fmt.Errorf("auto update is disabled on %s; install the latest release from %s/releases/latest", runtime.GOOS, strings.TrimRight(conf.Repo, "/"))
		log.Warnf("update core failed: %v", err)
		return err
	}

	filename, err := getDownloadFilename()
	if err != nil {
		log.Warnf("update core failed: %v", err)
		return err
	}

	downloadUrl := releaseDownloadURL(filename)
	log.Infof("download url: %s", downloadUrl)
	data, err := doRequestWithFallback(downloadUrl)
	if err != nil {
		log.Warnf("download failed: %v", err)
		return err
	}

	if len(data) == 0 {
		return fmt.Errorf("downloaded binary is empty (0 bytes)")
	}

	// SHA-256 checksum verification
	checksumURL := releaseDownloadURL("sha256sums.txt")
	expectedHash, err := fetchExpectedChecksum(checksumURL, filename)
	if err != nil {
		// 校验源不可用即拒绝更新：热更新是替换自身二进制的不可逆动作，
		// 未校验的下载体（截断/污染）一旦写入并重启会直接挂掉服务。
		// 更新失败可以随时重试，坏二进制无法自愈。
		log.Warnf("sha256sums.txt unavailable, aborting update (never install unverified binaries): %v", err)
		return fmt.Errorf("checksum verification unavailable: %w", err)
	}
	if err := verifySHA256(data, expectedHash); err != nil {
		log.Warnf("checksum verification failed: %v", err)
		return fmt.Errorf("checksum verification failed: %w", err)
	}
	log.Infof("SHA-256 checksum verified successfully")

	// Determine target path based on environment
	var targetDir string
	var updatedBinPath string
	var execPath, backupPath string

	if InContainer() {
		targetDir = ContainerDataDir()
		if err := os.MkdirAll(targetDir, 0755); err != nil {
			log.Warnf("failed to create data dir: %v", err)
			return fmt.Errorf("create data dir: %w", err)
		}
		updatedBinPath = filepath.Join(targetDir, "octopus-updated")
		log.Infof("container mode: updating binary to %s", updatedBinPath)
	} else {
		execPath, err = os.Executable()
		if err != nil {
			log.Warnf("get executable path failed: %v", err)
			return err
		}
		execPath, err = filepath.EvalSymlinks(execPath)
		if err != nil {
			log.Warnf("resolve symlink failed: %v", err)
			return err
		}
		targetDir = filepath.Dir(execPath)
		updatedBinPath = execPath
		backupPath = execPath + ".backup"
	}

	if backupPath != "" {
		if err := copyFile(execPath, backupPath); err != nil {
			log.Warnf("failed to backup current binary, aborting update: %v", err)
			return fmt.Errorf("backup current binary failed: %w", err)
		}
	}

	if err := applyBinary(data, strings.HasSuffix(filename, ".zip"), targetDir, updatedBinPath); err != nil {
		log.Warnf("update binary failed: %v", err)
		return err
	}
	log.Infof("update core success")
	restarting.Store(true)
	restartApp(updatedBinPath)
	return nil
}

func defaultApplyBinary(data []byte, isZip bool, targetDir, updatedBinPath string) error {
	return applyBinaryOnDisk(data, isZip, targetDir, updatedBinPath, verifyUpdatedBinary)
}

func applyBinaryOnDisk(data []byte, isZip bool, targetDir, updatedBinPath string, verify func(string) error) error {
	stagedPath, cleanupStage, err := stageBinary(data, isZip, targetDir, updatedBinPath)
	if err != nil {
		return err
	}
	defer cleanupStage()

	if err := syncFile(stagedPath); err != nil {
		return err
	}
	if verify != nil {
		if err := verify(stagedPath); err != nil {
			return err
		}
	}
	if err := atomicReplace(stagedPath, updatedBinPath); err != nil {
		return err
	}
	return syncDir(targetDir)
}

func stageBinary(data []byte, isZip bool, targetDir, updatedBinPath string) (string, func(), error) {
	stagedPath := tempSiblingPath(updatedBinPath)
	if isZip {
		stageDir := stagedPath + ".dir"
		if err := os.Mkdir(stageDir, 0755); err != nil {
			return "", nil, fmt.Errorf("create staging dir: %w", err)
		}
		cleanup := func() {
			_ = os.Remove(stagedPath)
			_ = os.RemoveAll(stageDir)
		}
		if err := unzip(data, stageDir); err != nil {
			log.Warnf("unzip failed: %v", err)
			cleanup()
			return "", nil, err
		}
		extracted := filepath.Join(stageDir, "octopus")
		if runtime.GOOS == "windows" {
			extracted += ".exe"
		}
		if err := copyFile(extracted, stagedPath); err != nil {
			cleanup()
			return "", nil, fmt.Errorf("stage extracted binary: %w", err)
		}
		return stagedPath, cleanup, nil
	}
	cleanup := func() { _ = os.Remove(stagedPath) }
	file, err := os.OpenFile(stagedPath, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0755)
	if err != nil {
		return "", nil, fmt.Errorf("create staged binary: %w", err)
	}
	writeErr := func() error {
		defer func() { _ = file.Close() }()
		if _, err := file.Write(data); err != nil {
			return fmt.Errorf("write staged binary: %w", err)
		}
		return file.Sync()
	}()
	if writeErr != nil {
		cleanup()
		return "", nil, writeErr
	}
	return stagedPath, cleanup, nil
}

func tempSiblingPath(path string) string {
	return fmt.Sprintf("%s.tmp.%d.%d", path, time.Now().UnixNano(), tmpNonce.Add(1))
}

func syncFile(path string) error {
	file, err := os.OpenFile(path, os.O_RDONLY, 0)
	if err != nil {
		return fmt.Errorf("open staged binary for sync: %w", err)
	}
	defer func() { _ = file.Close() }()
	if err := file.Sync(); err != nil {
		return fmt.Errorf("sync staged binary: %w", err)
	}
	return nil
}

func syncDir(dir string) error {
	handle, err := os.Open(dir)
	if err != nil {
		return fmt.Errorf("open target dir for sync: %w", err)
	}
	defer func() { _ = handle.Close() }()
	if err := handle.Sync(); err != nil {
		return fmt.Errorf("sync target dir: %w", err)
	}
	return nil
}

func atomicReplace(stagedPath, targetPath string) error {
	if runtime.GOOS == "windows" {
		backup := targetPath + ".replace-old"
		_ = os.Remove(backup)
		if err := os.Rename(targetPath, backup); err != nil && !os.IsNotExist(err) {
			return fmt.Errorf("rotate target binary: %w", err)
		}
		if err := os.Rename(stagedPath, targetPath); err != nil {
			if rbErr := os.Rename(backup, targetPath); rbErr != nil {
				log.Errorf("windows replace rollback failed: %v (backup at %s)", rbErr, backup)
			}
			return fmt.Errorf("replace target binary: %w", err)
		}
		_ = os.Remove(backup)
		return nil
	}
	if err := os.Rename(stagedPath, targetPath); err != nil {
		return fmt.Errorf("replace target binary: %w", err)
	}
	return nil
}

// verifySHA256 checks that the SHA-256 hash of data matches expectedHash.
func verifySHA256(data []byte, expectedHash string) error {
	actual := sha256.Sum256(data)
	actualHex := hex.EncodeToString(actual[:])
	if !strings.EqualFold(actualHex, strings.TrimSpace(expectedHash)) {
		return fmt.Errorf("checksum mismatch: expected %s, got %s", expectedHash, actualHex)
	}
	return nil
}

// fetchExpectedChecksum downloads sha256sums.txt and returns the hash for filename.
func fetchExpectedChecksum(checksumURL string, filename string) (string, error) {
	data, err := doRequestWithFallback(checksumURL)
	if err != nil {
		return "", fmt.Errorf("download sha256sums.txt: %w", err)
	}

	scanner := bufio.NewScanner(bytes.NewReader(data))
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}
		parts := strings.Fields(line)
		if len(parts) >= 2 && parts[1] == filename {
			return parts[0], nil
		}
	}
	return "", fmt.Errorf("checksum for %s not found in sha256sums.txt", filename)
}

// copyFile copies src to dst for backup purposes.
func copyFile(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer func() { _ = in.Close() }()
	out, err := os.OpenFile(dst, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0644)
	if err != nil {
		return err
	}
	_, copyErr := io.Copy(out, in)
	syncErr := out.Sync()
	closeErr := out.Close()
	if copyErr != nil {
		return copyErr
	}
	if syncErr != nil {
		return syncErr
	}
	if closeErr != nil {
		return closeErr
	}
	return os.Chmod(dst, 0755)
}

func AutoUpdateSupported() bool {
	return autoUpdateSupported(runtime.GOOS)
}

func autoUpdateSupported(goos string) bool {
	return goos != "windows"
}

func getDownloadFilename() (string, error) {
	arch := runtime.GOARCH
	goos := runtime.GOOS

	switch goos {
	case "windows":
		switch arch {
		case "386":
			return "octopus-windows-x86.zip", nil
		case "amd64":
			return "octopus-windows-x86_64.zip", nil
		}
	case "darwin":
		switch arch {
		case "amd64":
			return "octopus-darwin-x86_64.zip", nil
		case "arm64":
			return "octopus-darwin-arm64.zip", nil
		}
	case "linux":
		switch arch {
		case "386":
			return "octopus-linux-x86", nil
		case "amd64":
			return "octopus-linux-x86_64", nil
		case "arm":
			return "octopus-linux-armv7", nil
		case "arm64":
			return "octopus-linux-arm64", nil
		}
	}
	return "", fmt.Errorf("unsupported platform: %s/%s", goos, arch)
}

func restartExecutable(execPath string) {
	shutdown.Shutdown()

	log.Infof("restarting: %q %q", execPath, os.Args[1:])

	if runtime.GOOS == "windows" {
		cmd := exec.Command(execPath, os.Args[1:]...)
		cmd.Stdin = os.Stdin
		cmd.Stdout = os.Stdout
		cmd.Stderr = os.Stderr
		if err := cmd.Start(); err != nil {
			// B250913-15：启动失败若只打日志，旧进程继续跑新标志位
			// （restarting=true 永久拒绝后续更新）且无进程接管。回滚备份后
			// 退出，交给进程管理器用旧版本拉起。
			log.Errorf("restarting failed: %v (rolling back and exiting)", err)
			rollbackUpdatedBinary(execPath)
			os.Exit(1)
		}
		os.Exit(0)
	}

	if err := syscall.Exec(execPath, os.Args, os.Environ()); err != nil {
		log.Errorf("restarting failed: %v (rolling back and exiting)", err)
		rollbackUpdatedBinary(execPath)
		os.Exit(1)
	}
}

// verifyUpdatedBinary 确认二进制存在、是常规文件、非空且具备可执行位。
func verifyUpdatedBinary(path string) error {
	info, err := os.Stat(path)
	if err != nil {
		return fmt.Errorf("updated binary missing at %s: %w", path, err)
	}
	if !info.Mode().IsRegular() {
		return fmt.Errorf("updated binary path is a directory: %s", path)
	}
	if info.Size() == 0 {
		return fmt.Errorf("updated binary is empty: %s", path)
	}
	if runtime.GOOS != "windows" {
		if info.Mode().Perm()&0111 == 0 {
			return fmt.Errorf("updated binary is not executable: %s", path)
		}
	}
	return nil
}

// rollbackUpdatedBinary 用 .backup 恢复旧二进制（尽力而为；容器路径无备份）。
func rollbackUpdatedBinary(execPath string) {
	backupPath := execPath + ".backup"
	if _, err := os.Stat(backupPath); err != nil {
		log.Warnf("no backup to roll back at %s", backupPath)
		return
	}
	if err := os.Rename(backupPath, execPath); err != nil {
		log.Errorf("rollback failed: %v (backup at %s)", err, backupPath)
		return
	}
	log.Warnf("rolled back updated binary from %s", backupPath)
}
