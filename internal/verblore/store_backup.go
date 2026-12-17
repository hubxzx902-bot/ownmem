package verblore

import (
	"context"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

const (
	defaultBackupKeep     = 7
	maxBackupKeep         = 90
	defaultBackupInterval = 24 * time.Hour
	backupFilePrefix      = "verblore-"
	backupFileSuffix      = ".sqlite"
	backupTempPrefix      = ".verblore-backup-"
)

type BackupConfig struct {
	Dir      string
	Interval time.Duration
	Keep     int
}

type BackupStatus struct {
	Enabled       bool   `json:"backup_enabled"`
	IntervalHours int    `json:"backup_interval_hours,omitempty"`
	Keep          int    `json:"backup_keep,omitempty"`
	Count         int    `json:"backup_count"`
	LastAt        string `json:"backup_last_at,omitempty"`
	LastBytes     int64  `json:"backup_last_bytes,omitempty"`
	LastError     string `json:"backup_last_error,omitempty"`
}

type backupTracker struct {
	mu        sync.Mutex
	cfg       BackupConfig
	lastError string
}

type backupEntry struct {
	name    string
	path    string
	modTime time.Time
	size    int64
}

func (s *Store) normalizeBackupConfig(cfg BackupConfig) (BackupConfig, error) {
	if cfg.Interval <= 0 {
		return BackupConfig{}, nil
	}
	if cfg.Keep <= 0 {
		cfg.Keep = defaultBackupKeep
	}
	if cfg.Keep > maxBackupKeep {
		return BackupConfig{}, fmt.Errorf("backup-keep 需在 1 到 %d 之间", maxBackupKeep)
	}
	if strings.TrimSpace(cfg.Dir) == "" {
		cfg.Dir = filepath.Join(s.cfg.dir, "backups")
	}
	abs, err := filepath.Abs(cfg.Dir)
	if err != nil {
		return BackupConfig{}, errors.New("无效的备份目录路径")
	}
	if abs == "/" || abs == s.cfg.dir {
		return BackupConfig{}, errors.New("备份目录必须是独立的子目录")
	}
	cfg.Dir = abs
	return cfg, nil
}

func ensureBackupDir(dir string) error {
	if err := os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	st, err := os.Lstat(dir)
	if err != nil {
		return err
	}
	if !st.IsDir() || st.Mode()&os.ModeSymlink != 0 {
		return errors.New("备份目录不能是符号链接")
	}
	if hasInsecureUnixPerm(st.Mode()) {
		if err := os.Chmod(dir, 0700); err != nil {
			return err
		}
	}
	return nil
}

func listBackupEntries(dir string) ([]backupEntry, error) {
	entries, err := os.ReadDir(dir)
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var out []backupEntry
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || !strings.HasPrefix(name, backupFilePrefix) || !strings.HasSuffix(name, backupFileSuffix) {
			continue
		}
		full := filepath.Join(dir, name)
		info, err := os.Lstat(full)
		if err != nil || !info.Mode().IsRegular() {
			continue
		}
		out = append(out, backupEntry{
			name:    name,
			path:    full,
			modTime: info.ModTime(),
			size:    info.Size(),
		})
	}
	sort.Slice(out, func(i, j int) bool {
		if !out[i].modTime.Equal(out[j].modTime) {
			return out[i].modTime.After(out[j].modTime)
		}
		return out[i].name > out[j].name
	})
	return out, nil
}

func cleanStaleBackupTemps(dir string, now time.Time) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || !strings.HasPrefix(name, backupTempPrefix) {
			continue
		}
		full := filepath.Join(dir, name)
		info, err := os.Lstat(full)
		if err == nil && info.Mode().IsRegular() && now.Sub(info.ModTime()) > time.Hour {
			_ = os.Remove(full)
		}
	}
}

// runScheduledBackup creates an atomic, plaintext SQLite snapshot using VACUUM INTO
// (never including auth/ or settings.json), then prunes older rolling snapshots.
func (s *Store) runScheduledBackup(ctx context.Context, cfg BackupConfig) (string, error) {
	cfg, err := s.normalizeBackupConfig(cfg)
	if err != nil {
		return "", err
	}
	if cfg.Interval <= 0 {
		return "", errors.New("定时备份未启用")
	}
	if err := ensureBackupDir(cfg.Dir); err != nil {
		s.recordBackupError(err)
		return "", err
	}
	now := time.Now().UTC()
	cleanStaleBackupTemps(cfg.Dir, now)

	tmpPath := filepath.Join(cfg.Dir, fmt.Sprintf("%s%s-%s.tmp", backupTempPrefix, now.Format("20060102-150405"), randomID(6)))
	if _, err := s.db.ExecContext(ctx, "VACUUM INTO ?", tmpPath); err != nil {
		_ = os.Remove(tmpPath)
		s.recordBackupError(err)
		return "", err
	}
	if err := os.Chmod(tmpPath, 0600); err != nil {
		_ = os.Remove(tmpPath)
		s.recordBackupError(err)
		return "", err
	}
	stampName := now.Format("20060102-150405")
	finalPath := filepath.Join(cfg.Dir, backupFilePrefix+stampName+backupFileSuffix)
	for suffix := 1; ; suffix++ {
		if _, statErr := os.Lstat(finalPath); os.IsNotExist(statErr) {
			break
		}
		finalPath = filepath.Join(cfg.Dir, fmt.Sprintf("%s%s-%d%s", backupFilePrefix, stampName, suffix, backupFileSuffix))
	}
	if err := os.Rename(tmpPath, finalPath); err != nil {
		_ = os.Remove(tmpPath)
		s.recordBackupError(err)
		return "", err
	}
	s.recordBackupError(nil)
	s.pruneBackups(cfg.Dir, cfg.Keep)
	return finalPath, nil
}

func (s *Store) pruneBackups(dir string, keep int) {
	if keep <= 0 {
		return
	}
	entries, err := listBackupEntries(dir)
	if err != nil || len(entries) <= keep {
		return
	}
	for _, old := range entries[keep:] {
		_ = os.Remove(old.path)
	}
}

func (s *Store) recordBackupError(err error) {
	if s.backups == nil {
		return
	}
	s.backups.mu.Lock()
	defer s.backups.mu.Unlock()
	if err == nil {
		s.backups.lastError = ""
		return
	}
	s.backups.lastError = excerpt(err.Error(), 120)
}

func (s *Store) setBackupConfig(cfg BackupConfig) {
	if s.backups == nil {
		return
	}
	s.backups.mu.Lock()
	s.backups.cfg = cfg
	s.backups.mu.Unlock()
}

func (s *Store) backupStatus() BackupStatus {
	var out BackupStatus
	if s.backups == nil {
		return out
	}
	s.backups.mu.Lock()
	cfg := s.backups.cfg
	lastErr := s.backups.lastError
	s.backups.mu.Unlock()
	if cfg.Interval <= 0 || cfg.Dir == "" {
		return out
	}
	out.Enabled = true
	out.IntervalHours = max(1, int(cfg.Interval/time.Hour))
	out.Keep = cfg.Keep
	out.LastError = lastErr
	entries, err := listBackupEntries(cfg.Dir)
	if err == nil && len(entries) > 0 {
		out.Count = len(entries)
		out.LastAt = entries[0].modTime.UTC().Format(time.RFC3339)
		out.LastBytes = entries[0].size
	}
	return out
}

func (s *Store) backupDue(cfg BackupConfig, now time.Time) bool {
	entries, err := listBackupEntries(cfg.Dir)
	if err != nil || len(entries) == 0 {
		return true
	}
	return now.Sub(entries[0].modTime) >= cfg.Interval
}

func (s *Store) backupLoop(ctx context.Context, cfg BackupConfig) {
	norm, err := s.normalizeBackupConfig(cfg)
	if err != nil {
		log.Printf("Verblore 定时备份配置无效：%v", err)
		return
	}
	if norm.Interval <= 0 {
		return
	}
	s.setBackupConfig(norm)

	// Wait briefly after startup so initial HTTP healthcheck is never delayed.
	settle := min(30*time.Second, norm.Interval)
	timer := time.NewTimer(settle)
	select {
	case <-ctx.Done():
		timer.Stop()
		return
	case <-timer.C:
	}

	attempt := func() {
		if !s.backupDue(norm, time.Now()) {
			return
		}
		path, err := s.runScheduledBackup(ctx, norm)
		if err != nil {
			if ctx.Err() == nil {
				log.Printf("Verblore 定时明文备份失败：%v", err)
			}
			return
		}
		log.Printf("Verblore 定时明文备份完成：%s（保留最近 %d 份）", filepath.Base(path), norm.Keep)
	}

	attempt()
	poll := min(norm.Interval, 30*time.Minute)
	if poll < time.Second {
		poll = time.Second
	}
	tick := time.NewTicker(poll)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
			attempt()
		}
	}
}
