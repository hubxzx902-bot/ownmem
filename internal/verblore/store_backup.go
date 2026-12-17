package verblore

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/pbkdf2"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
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
	backupEncSuffix       = ".sqlite.enc"
	backupTempPrefix      = ".verblore-backup-"
	backupEncMagic        = "VLBE1"
	backupEncChunkSize    = 64 << 10
	backupPBKDF2Iter      = 200_000
)

type BackupConfig struct {
	Dir      string
	Interval time.Duration
	Keep     int
	KeyFile  string
}

type BackupStatus struct {
	Enabled       bool   `json:"backup_enabled"`
	Encrypted     bool   `json:"backup_encrypted,omitempty"`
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
	if strings.TrimSpace(cfg.KeyFile) != "" {
		kf, err := filepath.Abs(strings.TrimSpace(cfg.KeyFile))
		if err != nil {
			return BackupConfig{}, errors.New("无效的备份密钥文件路径")
		}
		if _, err := readBackupPassphrase(kf); err != nil {
			return BackupConfig{}, err
		}
		cfg.KeyFile = kf
	}
	return cfg, nil
}

func readBackupPassphrase(path string) (string, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return "", fmt.Errorf("无法读取备份密钥文件：%w", err)
	}
	if !info.Mode().IsRegular() || hasInsecureUnixPerm(info.Mode()) || info.Size() == 0 || info.Size() > 4096 {
		return "", errors.New("备份密钥文件必须是仅本人可读的非空普通文件（权限 0600）")
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	pass := strings.TrimSpace(string(raw))
	if len(pass) < 16 {
		return "", errors.New("备份密钥内容至少需要 16 个字符")
	}
	return pass, nil
}

func generateBackupKeyFile(path string) error {
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		return errors.New("目标密钥文件已存在，拒绝覆盖")
	}
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return err
	}
	key := base64.RawURLEncoding.EncodeToString(randomSecret(32)) + "\n"
	return os.WriteFile(path, []byte(key), 0600)
}

func encryptBackupFile(srcPath, dstPath, keyFile string) error {
	pass, err := readBackupPassphrase(keyFile)
	if err != nil {
		return err
	}
	salt := make([]byte, 16)
	if _, err := io.ReadFull(rand.Reader, salt); err != nil {
		return err
	}
	key, err := pbkdf2.Key(sha256.New, pass, salt, backupPBKDF2Iter, 32)
	if err != nil {
		return err
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return err
	}
	src, err := os.Open(srcPath)
	if err != nil {
		return err
	}
	defer src.Close()
	dst, err := os.OpenFile(dstPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0600)
	if err != nil {
		return err
	}
	defer func() {
		dst.Close()
		if err != nil {
			_ = os.Remove(dstPath)
		}
	}()
	if _, err = dst.Write([]byte(backupEncMagic)); err != nil {
		return err
	}
	if _, err = dst.Write(salt); err != nil {
		return err
	}
	buf := make([]byte, backupEncChunkSize)
	var lenBuf [4]byte
	for {
		n, rerr := src.Read(buf)
		if n > 0 {
			nonce := make([]byte, gcm.NonceSize())
			if _, err = io.ReadFull(rand.Reader, nonce); err != nil {
				return err
			}
			sealed := gcm.Seal(nil, nonce, buf[:n], nil)
			binary.BigEndian.PutUint32(lenBuf[:], uint32(len(sealed)))
			if _, err = dst.Write(nonce); err != nil {
				return err
			}
			if _, err = dst.Write(lenBuf[:]); err != nil {
				return err
			}
			if _, err = dst.Write(sealed); err != nil {
				return err
			}
		}
		if errors.Is(rerr, io.EOF) {
			break
		}
		if rerr != nil {
			err = rerr
			return err
		}
	}
	err = dst.Sync()
	return err
}

func decryptBackupFile(srcPath, dstPath, keyFile string) error {
	if _, err := os.Stat(dstPath); !os.IsNotExist(err) {
		return errors.New("输出文件已存在，拒绝覆盖")
	}
	pass, err := readBackupPassphrase(keyFile)
	if err != nil {
		return err
	}
	src, err := os.Open(srcPath)
	if err != nil {
		return err
	}
	defer src.Close()
	magic := make([]byte, len(backupEncMagic))
	if _, err := io.ReadFull(src, magic); err != nil || string(magic) != backupEncMagic {
		return errors.New("备份文件格式无效或不是加密备份")
	}
	salt := make([]byte, 16)
	if _, err := io.ReadFull(src, salt); err != nil {
		return errors.New("备份文件头损坏")
	}
	key, err := pbkdf2.Key(sha256.New, pass, salt, backupPBKDF2Iter, 32)
	if err != nil {
		return err
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return err
	}
	dst, err := os.OpenFile(dstPath, os.O_CREATE|os.O_WRONLY|os.O_EXCL, 0600)
	if err != nil {
		return err
	}
	defer func() {
		dst.Close()
		if err != nil {
			_ = os.Remove(dstPath)
		}
	}()
	nonce := make([]byte, gcm.NonceSize())
	var lenBuf [4]byte
	for {
		_, rerr := io.ReadFull(src, nonce)
		if errors.Is(rerr, io.EOF) {
			break
		}
		if rerr != nil {
			err = errors.New("加密备份数据不完整")
			return err
		}
		if _, err = io.ReadFull(src, lenBuf[:]); err != nil {
			err = errors.New("加密备份块长度损坏")
			return err
		}
		clen := binary.BigEndian.Uint32(lenBuf[:])
		if clen == 0 || clen > backupEncChunkSize+1024 {
			err = errors.New("加密备份块大小异常")
			return err
		}
		ct := make([]byte, clen)
		if _, err = io.ReadFull(src, ct); err != nil {
			err = errors.New("加密备份密文截断")
			return err
		}
		plain, oerr := gcm.Open(nil, nonce, ct, nil)
		if oerr != nil {
			err = errors.New("备份解密失败：密钥不匹配或文件已被篡改")
			return err
		}
		if _, err = dst.Write(plain); err != nil {
			return err
		}
	}
	err = dst.Sync()
	return err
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
		if entry.IsDir() || !strings.HasPrefix(name, backupFilePrefix) || (!strings.HasSuffix(name, backupFileSuffix) && !strings.HasSuffix(name, backupEncSuffix)) {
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
	suffixExt := backupFileSuffix
	publishPath := tmpPath
	if cfg.KeyFile != "" {
		suffixExt = backupEncSuffix
		encTmp := tmpPath + ".enc"
		if err := encryptBackupFile(tmpPath, encTmp, cfg.KeyFile); err != nil {
			_ = os.Remove(tmpPath)
			_ = os.Remove(encTmp)
			s.recordBackupError(err)
			return "", err
		}
		_ = os.Remove(tmpPath)
		publishPath = encTmp
	}
	finalPath := filepath.Join(cfg.Dir, backupFilePrefix+stampName+suffixExt)
	for suffix := 1; ; suffix++ {
		if _, statErr := os.Lstat(finalPath); os.IsNotExist(statErr) {
			break
		}
		finalPath = filepath.Join(cfg.Dir, fmt.Sprintf("%s%s-%d%s", backupFilePrefix, stampName, suffix, suffixExt))
	}
	if err := os.Rename(publishPath, finalPath); err != nil {
		_ = os.Remove(publishPath)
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
	out.Encrypted = cfg.KeyFile != ""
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
