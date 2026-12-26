package webdav

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/url"
	"os"
	"path"
	"sort"
	"strings"
	"time"

	"github.com/bestruirui/octopus/internal/model"
	"github.com/bestruirui/octopus/internal/op"
	"github.com/bestruirui/octopus/internal/utils/log"
	"github.com/studio-b12/gowebdav"
)

const (
	backupPrefix            = "octopus-backup-"
	backupJSONSuffix        = ".json"
	backupZipSuffix         = ".zip"
	maxWebDAVBackupFileSize = 128 << 20
)

type BackupInfo struct {
	Name       string    `json:"name"`
	Size       int64     `json:"size"`
	ModifiedAt time.Time `json:"modified_at"`
}

func RunBackup(ctx context.Context) error {
	return runBackupWithLimit(ctx, maxWebDAVBackupFileSize)
}

func runBackupWithLimit(ctx context.Context, maxSize int64) error {
	cfg, err := LoadConfig()
	if err != nil {
		return err
	}

	// 备份包含全部站点凭据（含明文 API Key/密码），传输通道必须留痕；
	// http 目标意味着凭据明文过网，至少要在日志里留下可检索的告警。
	if u, parseErr := url.Parse(cfg.URL); parseErr != nil || u.Scheme == "" {
		log.Warnf("SECURITY AUDIT: webdav backup URL is not a parseable absolute URL; backup contains all site credentials in cleartext")
	} else if u.Scheme == "http" {
		log.Warnf("SECURITY AUDIT: webdav backup target uses plaintext http (%s host); backup contains all site credentials in cleartext", u.Host)
	}

	temp, err := os.CreateTemp("", "octopus-webdav-backup-*.zip")
	if err != nil {
		return fmt.Errorf("failed to create temporary backup: %w", err)
	}
	tempName := temp.Name()
	defer func() {
		_ = temp.Close()
		_ = os.Remove(tempName)
	}()
	if err := op.DBExportZip(ctx, temp, false, cfg.IncludeStats); err != nil {
		return fmt.Errorf("failed to export database: %w", err)
	}
	stat, err := temp.Stat()
	if err != nil {
		return fmt.Errorf("failed to stat temporary backup: %w", err)
	}
	if stat.Size() > maxSize {
		return fmt.Errorf("backup exceeds upload size limit")
	}
	if _, err := temp.Seek(0, io.SeekStart); err != nil {
		return fmt.Errorf("failed to rewind temporary backup: %w", err)
	}

	c, err := NewClient(cfg)
	if err != nil {
		return err
	}
	_ = c.MkdirAll(cfg.BackupPath, 0755)

	filename := backupFilename()
	remotePath := path.Join(cfg.BackupPath, filename)

	if err := c.WriteStreamWithLength(remotePath, temp, stat.Size(), 0644); err != nil {
		return fmt.Errorf("failed to upload backup: %w", err)
	}

	// 与手动导出同口径：自动备份同样把全部凭据送出实例边界，必须留痕。
	// 自动触发没有人工确认环节，这条日志是唯一的追溯点。
	log.Warnf("SECURITY AUDIT: webdav backup uploaded (file=%s size=%d include_stats=%t)", filename, stat.Size(), cfg.IncludeStats)

	enforceRetention(c, cfg.BackupPath, cfg.RetentionCount)
	return nil
}

func backupFilename() string {
	var suffix [4]byte
	if _, err := rand.Read(suffix[:]); err != nil {
		return backupPrefix + time.Now().UTC().Format("20060102150405.000000000") + backupZipSuffix
	}
	return backupPrefix +
		time.Now().UTC().Format("20060102150405.000000000") +
		"-" + hex.EncodeToString(suffix[:]) +
		backupZipSuffix
}

func ListBackups(ctx context.Context) ([]BackupInfo, error) {
	cfg, err := LoadConfig()
	if err != nil {
		return nil, err
	}

	c, err := NewClient(cfg)
	if err != nil {
		return nil, err
	}
	files, err := c.ReadDir(cfg.BackupPath)
	if err != nil {
		return nil, fmt.Errorf("failed to list backup directory: %w", err)
	}

	var backups []BackupInfo
	for _, f := range files {
		if f.IsDir() || !isBackupFile(f.Name()) {
			continue
		}
		backups = append(backups, BackupInfo{
			Name:       f.Name(),
			Size:       f.Size(),
			ModifiedAt: f.ModTime(),
		})
	}

	sort.Slice(backups, func(i, j int) bool {
		return backups[i].Name > backups[j].Name
	})
	return backups, nil
}

func RestoreFromBackup(ctx context.Context, filename string) (*model.DBImportResult, error) {
	if !isBackupFile(filename) {
		return nil, fmt.Errorf("invalid backup filename")
	}

	cfg, err := LoadConfig()
	if err != nil {
		return nil, err
	}

	c, err := NewClient(cfg)
	if err != nil {
		return nil, err
	}
	remotePath := path.Join(cfg.BackupPath, filename)

	stream, err := c.ReadStream(remotePath)
	if err != nil {
		return nil, fmt.Errorf("failed to download backup: %w", err)
	}
	defer func() { _ = stream.Close() }()

	temp, err := os.CreateTemp("", "octopus-webdav-restore-*")
	if err != nil {
		return nil, fmt.Errorf("failed to create temporary restore file: %w", err)
	}
	tempName := temp.Name()
	defer func() {
		_ = temp.Close()
		_ = os.Remove(tempName)
	}()
	written, err := io.Copy(temp, io.LimitReader(stream, maxWebDAVBackupFileSize+1))
	if err != nil {
		return nil, fmt.Errorf("failed to download backup: %w", err)
	}
	if written > maxWebDAVBackupFileSize {
		return nil, fmt.Errorf("backup exceeds restore size limit")
	}
	if _, err := temp.Seek(0, io.SeekStart); err != nil {
		return nil, fmt.Errorf("failed to rewind restore file: %w", err)
	}

	// F07：restore 真正 import 前丢弃进程内 transient 状态（relay log / usage facts pending）——
	// 否则旧队列会在备份覆盖后以新库 ID 回灌备份时点之后的事件。
	// 注意：JSON 路径先解码校验成功后再丢弃（P0 修正：解码失败不白丢 pending）。
	var result *model.DBImportResult
	if strings.HasSuffix(filename, backupZipSuffix) {
		op.DiscardTransientState()
		result, err = op.DBImportZip(ctx, temp, written)
	} else {
		var dump model.DBDump
		decoder := json.NewDecoder(temp)
		if err := decoder.Decode(&dump); err != nil {
			return nil, fmt.Errorf("failed to parse backup: %w", err)
		}
		var trailing any
		if err := decoder.Decode(&trailing); err != io.EOF {
			if err == nil {
				return nil, fmt.Errorf("failed to parse backup: trailing JSON value")
			}
			return nil, fmt.Errorf("failed to parse backup: %w", err)
		}
		op.DiscardTransientState()
		result, err = op.DBImportIncremental(ctx, &dump)
	}
	if err != nil {
		return nil, fmt.Errorf("failed to import backup: %w", err)
	}

	if err := op.InitCache(); err != nil {
		log.Warnf("cache refresh after webdav restore failed: %v", err)
	}
	// scheduler 间隔刷新由调用方 handler（restoreWebDAVBackup）负责——webdav 包
	// 不 import task（task → webdav 存在依赖，反向会造成 import cycle）。

	return result, nil
}

func enforceRetention(c *gowebdav.Client, backupPath string, count int) {
	files, err := c.ReadDir(backupPath)
	if err != nil {
		return
	}

	var backupNames []string
	for _, f := range files {
		if !f.IsDir() && isBackupFile(f.Name()) {
			backupNames = append(backupNames, f.Name())
		}
	}

	sort.Strings(backupNames)

	if len(backupNames) <= count {
		return
	}

	toDelete := backupNames[:len(backupNames)-count]
	for _, name := range toDelete {
		remotePath := path.Join(backupPath, name)
		if err := c.Remove(remotePath); err != nil {
			log.Warnf("failed to delete old backup %s: %v", name, err)
		}
	}
}

func isBackupFile(name string) bool {
	if strings.Contains(name, "/") || strings.Contains(name, "\\") || strings.Contains(name, "..") {
		return false
	}
	return strings.HasPrefix(name, backupPrefix) &&
		(strings.HasSuffix(name, backupJSONSuffix) || strings.HasSuffix(name, backupZipSuffix))
}
