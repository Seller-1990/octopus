package handlers

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/bestruirui/octopus/internal/model"
	"github.com/bestruirui/octopus/internal/op"
	"github.com/bestruirui/octopus/internal/server/middleware"
	"github.com/bestruirui/octopus/internal/server/resp"
	"github.com/bestruirui/octopus/internal/server/router"
	"github.com/bestruirui/octopus/internal/task"
	"github.com/bestruirui/octopus/internal/utils/log"
	"github.com/bestruirui/octopus/internal/utils/safe"
	"github.com/gin-gonic/gin"
)

var projectedAutoGroupQueued atomic.Bool

const maxDBImportUploadBytes = 128 << 20
const maxDBImportMultipartOverhead = 1 << 20

func init() {
	router.NewGroupRouter("/api/v1/setting").
		Use(middleware.Auth()).
		AddRoute(
			router.NewRoute("/list", http.MethodGet).
				Handle(getSettingList),
		).
		AddRoute(
			router.NewRoute("/set", http.MethodPost).
				Use(middleware.RequireJSON()).
				Handle(setSetting),
		).
		AddRoute(
			router.NewRoute("/export", http.MethodGet).
				Handle(exportDB),
		).
		AddRoute(
			router.NewRoute("/import", http.MethodPost).
				Handle(importDB),
		)
}

func getSettingList(c *gin.Context) {
	settings, err := op.SettingList(c.Request.Context())
	if err != nil {
		log.Errorf("failed to get setting list: %v", err)
		resp.InternalError(c)
		return
	}
	resp.Success(c, settings)
}

func setSetting(c *gin.Context) {
	var setting model.Setting
	if err := c.ShouldBindJSON(&setting); err != nil {
		resp.Error(c, http.StatusBadRequest, err.Error())
		return
	}
	if err := setting.Validate(); err != nil {
		resp.Error(c, http.StatusBadRequest, err.Error())
		return
	}
	if setting.Key == model.SettingKeyJWTSecret {
		resp.Error(c, http.StatusBadRequest, "setting cannot be changed through this endpoint")
		return
	}
	if err := op.SettingSetString(setting.Key, setting.Value); err != nil {
		log.Errorf("failed to set setting %s: %v", setting.Key, err)
		resp.InternalError(c)
		return
	}
	if setting.Key == model.SettingKeyDefaultMultiplierCap {
		if _, _, err := op.EnforceMultiplierCap(c.Request.Context()); err != nil {
			log.Errorf("failed to enforce multiplier cap: %v", err)
			resp.InternalError(c)
			return
		}
	}
	switch setting.Key {
	case model.SettingKeyModelInfoUpdateInterval,
		model.SettingKeySyncLLMInterval,
		model.SettingKeySiteSyncInterval,
		model.SettingKeySiteCheckinInterval,
		model.SettingKeyStatsSaveInterval,
		model.SettingKeyOutlierRetireInterval,
		model.SettingKeyWebDAVBackupInterval:
		if err := task.UpdateSettingInterval(setting.Key, setting.Value); err != nil {
			log.Errorf("failed to update setting interval for %s: %v", setting.Key, err)
			resp.InternalError(c)
			return
		}
	case model.SettingKeyProjectedChannelAutoGroupEnabled:
		mode, _ := model.ParseAutoGroupSettingValue(setting.Value)
		if mode != model.AutoGroupTypeNone && projectedAutoGroupQueued.CompareAndSwap(false, true) {
			safe.Go("projected-channel-auto-group-all", func() {
				defer projectedAutoGroupQueued.Store(false)
				ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
				defer cancel()
				if err := op.AutoGroupAllProjectedChannels(ctx); err != nil {
					log.Warnf("failed to auto group all projected channels: %v", err)
				}
			})
		}
	}
	if responseSetting, ok := op.SettingForClient(setting); ok {
		resp.Success(c, responseSetting)
		return
	}
	resp.Success(c, nil)
}

func exportDB(c *gin.Context) {
	includeLogs, _ := strconv.ParseBool(c.DefaultQuery("include_logs", "false"))
	includeStats, _ := strconv.ParseBool(c.DefaultQuery("include_stats", "false"))
	format := strings.ToLower(strings.TrimSpace(c.DefaultQuery("format", "json")))
	if format != "json" && format != "zip" {
		resp.Error(c, http.StatusBadRequest, "invalid format")
		return
	}
	if err := validateDBExportOptions(format, includeLogs, includeStats); err != nil {
		resp.Error(c, http.StatusBadRequest, err.Error())
		return
	}
	// 备份包含全部站点凭证，导出行为必须留痕
	log.Warnf("SECURITY AUDIT: database backup exported from IP %s (format=%s, include_logs=%t, include_stats=%t)",
		c.ClientIP(), format, includeLogs, includeStats)

	if format == "zip" {
		filename := "octopus-export-" + time.Now().Format("20060102150405") + ".zip"
		// 先落临时文件再回传：导出中途中止（容量守卫/DB 错误）时返回干净的
		// 500，客户端不会把 200 + 截断 zip 当成功备份保存（DR 假象）。
		temp, err := os.CreateTemp("", "octopus-export-*.zip")
		if err != nil {
			log.Errorf("failed to create export temp file: %v", err)
			resp.Error(c, http.StatusInternalServerError, "failed to create export temp file")
			return
		}
		tempName := temp.Name()
		defer func() {
			_ = temp.Close()
			_ = os.Remove(tempName)
		}()
		if err := op.DBExportZip(c.Request.Context(), temp, includeLogs, includeStats); err != nil {
			// 原始错误只进日志（可能含表结构/路径等内部信息），对外给固定文案
			log.Errorf("zip export failed: %v", err)
			resp.Error(c, http.StatusInternalServerError, "zip export failed; see server logs for details")
			return
		}
		stat, err := temp.Stat()
		if err != nil {
			resp.Error(c, http.StatusInternalServerError, "failed to stat exported backup")
			return
		}
		if _, err := temp.Seek(0, io.SeekStart); err != nil {
			resp.Error(c, http.StatusInternalServerError, "failed to read exported backup")
			return
		}
		c.Header("Content-Type", "application/zip")
		c.Header("Content-Disposition", "attachment; filename=\""+filename+"\"")
		c.Header("Content-Length", strconv.FormatInt(stat.Size(), 10))
		if _, err := io.Copy(c.Writer, temp); err != nil {
			log.Warnf("zip export stream to client failed: %v", err)
		}
		return
	}

	dump, err := op.DBExportAll(c.Request.Context(), includeLogs, includeStats)
	if err != nil {
		log.Errorf("failed to export database: %v", err)
		resp.InternalError(c)
		return
	}

	c.Header("Content-Type", "application/json")
	c.Header("Content-Disposition", "attachment; filename=\"octopus-export-"+time.Now().Format("20060102150405")+".json\"")
	c.JSON(http.StatusOK, dump)
}

func validateDBExportOptions(format string, includeLogs, includeStats bool) error {
	if format == "json" && includeLogs {
		return fmt.Errorf("JSON exports cannot include logs; use ZIP format")
	}
	if format == "json" && includeStats {
		return fmt.Errorf("JSON exports cannot include stats; use ZIP format")
	}
	return nil
}

func importDB(c *gin.Context) {
	var dump model.DBDump
	var result *model.DBImportResult
	var importErr error

	// 导入会全量覆盖数据库（含全部凭证与配置），必须留痕
	log.Warnf("SECURITY AUDIT: database import triggered from IP %s", c.ClientIP())

	// F07：restore 真正执行 import 前丢弃进程内 transient 状态（relay log / usage facts pending）——
	// 否则旧队列会在备份覆盖后以新库 ID 回灌备份时点之后的事件。
	// 注意：丢弃须在「解析/校验成功、确认要写库」之后，解码失败/格式非法不应白丢 pending
	// （P0 修正：原实现在 handler 顶部无条件丢弃，损坏备份返回 400 时 pending 已丢失）。
	// 先 flush 再丢弃：key 级计费（ChannelKeyRecordUse 的 TotalCost）只在内存且无周期
	// 落库任务（SaveCache 仅注册为停机钩子），若不 flush 直接 InitCache 重建缓存，
	// 自上次停机以来的 key 成本账本会随脏标记一起静默蒸发。
	discardBeforeImport := func() {
		if err := op.SaveCache(); err != nil {
			log.Warnf("flush in-memory caches before import: %v", err)
		}
		op.DiscardTransientState()
	}

	contentType := c.GetHeader("Content-Type")
	if strings.Contains(contentType, "multipart/form-data") {
		if c.Request.ContentLength > maxDBImportUploadBytes+maxDBImportMultipartOverhead {
			resp.Error(c, http.StatusRequestEntityTooLarge, "backup file exceeds upload limit")
			return
		}
		c.Request.Body = http.MaxBytesReader(
			c.Writer,
			c.Request.Body,
			maxDBImportUploadBytes+maxDBImportMultipartOverhead,
		)
		fh, err := c.FormFile("file")
		if err != nil {
			var tooLarge *http.MaxBytesError
			if errors.As(err, &tooLarge) {
				resp.Error(c, http.StatusRequestEntityTooLarge, "backup file exceeds upload limit")
				return
			}
			resp.Error(c, http.StatusBadRequest, "missing upload file field 'file'")
			return
		}
		f, err := fh.Open()
		if err != nil {
			resp.Error(c, http.StatusBadRequest, err.Error())
			return
		}
		defer func() { _ = f.Close() }()
		if fh.Size > maxDBImportUploadBytes {
			resp.Error(c, http.StatusRequestEntityTooLarge, "backup file exceeds upload limit")
			return
		}
		if isZipBackup(
			fh.Filename,
			fh.Header.Get("Content-Type"),
			f,
		) {
			discardBeforeImport()
			result, importErr = op.DBImportZip(c.Request.Context(), f, fh.Size)
		} else {
			body, err := readLimitedBackup(f, maxDBImportUploadBytes)
			if err != nil {
				resp.Error(c, http.StatusBadRequest, err.Error())
				return
			}
			importErr = decodeDBDump(body, &dump)
		}
	} else {
		if strings.Contains(contentType, "application/zip") {
			temp, err := os.CreateTemp("", "octopus-import-*.zip")
			if err != nil {
				resp.Error(c, http.StatusBadRequest, err.Error())
				return
			}
			tempName := temp.Name()
			defer func() {
				_ = temp.Close()
				_ = os.Remove(tempName)
			}()
			written, err := io.Copy(
				temp,
				io.LimitReader(c.Request.Body, maxDBImportUploadBytes+1),
			)
			if err != nil {
				resp.Error(c, http.StatusBadRequest, err.Error())
				return
			}
			if written > maxDBImportUploadBytes {
				resp.Error(c, http.StatusRequestEntityTooLarge, "backup file exceeds upload limit")
				return
			}
			discardBeforeImport()
			result, importErr = op.DBImportZip(c.Request.Context(), temp, written)
		} else {
			body, err := readLimitedBackup(c.Request.Body, maxDBImportUploadBytes)
			if err != nil {
				resp.Error(c, http.StatusBadRequest, err.Error())
				return
			}
			importErr = decodeDBDump(body, &dump)
		}
	}

	if importErr != nil {
		status := http.StatusBadRequest
		if errors.Is(importErr, errBackupUploadTooLarge) {
			status = http.StatusRequestEntityTooLarge
		}
		resp.Error(c, status, importErr.Error())
		return
	}
	if result == nil {
		discardBeforeImport()
		result, importErr = op.DBImportIncremental(c.Request.Context(), &dump)
		if importErr != nil {
			resp.Error(c, http.StatusBadRequest, importErr.Error())
			return
		}
	}

	if err := op.InitCache(); err != nil {
		log.Warnf("cache refresh after import failed: %v", err)
	}
	if err := task.ReloadSettingIntervals(); err != nil {
		log.Warnf("scheduler interval refresh after import failed: %v", err)
	}

	resp.Success(c, result)
}

func readLimitedBackup(reader io.Reader, limit int64) ([]byte, error) {
	body, err := io.ReadAll(io.LimitReader(reader, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(body)) > limit {
		return nil, errBackupUploadTooLarge
	}
	return body, nil
}

var errBackupUploadTooLarge = errors.New("backup file exceeds upload limit")

func isZipBackup(filename, contentType string, reader io.ReaderAt) bool {
	if strings.EqualFold(filepath.Ext(filename), ".zip") ||
		strings.Contains(strings.ToLower(contentType), "application/zip") {
		return true
	}
	var signature [4]byte
	n, err := reader.ReadAt(signature[:], 0)
	return err == nil && n == len(signature) &&
		string(signature[:]) == "PK\x03\x04"
}

func decodeDBDump(body []byte, dump *model.DBDump) error {
	if dump == nil {
		return json.Unmarshal(body, &struct{}{})
	}

	if err := json.Unmarshal(body, dump); err != nil {
		return err
	}

	if dump.Version == 0 &&
		len(dump.Channels) == 0 &&
		len(dump.Sites) == 0 &&
		len(dump.SiteAccounts) == 0 &&
		len(dump.SiteTokens) == 0 &&
		len(dump.SiteUserGroups) == 0 &&
		len(dump.SiteModels) == 0 &&
		len(dump.SiteChannelBindings) == 0 &&
		len(dump.Groups) == 0 &&
		len(dump.GroupItems) == 0 &&
		len(dump.Settings) == 0 &&
		len(dump.APIKeys) == 0 &&
		len(dump.LLMInfos) == 0 &&
		len(dump.RelayLogs) == 0 &&
		len(dump.StatsDaily) == 0 &&
		len(dump.StatsHourly) == 0 &&
		len(dump.StatsTotal) == 0 &&
		len(dump.StatsChannel) == 0 &&
		len(dump.StatsModel) == 0 &&
		len(dump.StatsAPIKey) == 0 {
		var wrapper struct {
			Code    int             `json:"code"`
			Message string          `json:"message"`
			Data    json.RawMessage `json:"data"`
		}
		if err := json.Unmarshal(body, &wrapper); err == nil && len(wrapper.Data) > 0 {
			return json.Unmarshal(wrapper.Data, dump)
		}
	}

	return nil
}

// countingResponseWriter wraps gin.ResponseWriter to track whether the body
// has started, so callers can choose to emit a JSON error if the underlying
// stream failed before any bytes were committed.
type countingResponseWriter struct {
	gin.ResponseWriter
	bytesWritten int64
}

func (w *countingResponseWriter) Write(b []byte) (int, error) {
	n, err := w.ResponseWriter.Write(b)
	w.bytesWritten += int64(n)
	return n, err
}

func (w *countingResponseWriter) WriteString(s string) (int, error) {
	n, err := w.ResponseWriter.WriteString(s)
	w.bytesWritten += int64(n)
	return n, err
}
