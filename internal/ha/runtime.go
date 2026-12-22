package ha

import (
	"encoding/json"
	"errors"
	"net"
	"os"
	"path/filepath"
	"time"
)

const (
	RuntimeDirectory = "/run/404-probe-ha"
	WorkDirectory    = "/var/lib/404-probe-ha"
)

var bootInstance = readBootInstance

type moment struct {
	wall time.Time
	boot time.Duration
}

func clockNow() (moment, error) {
	boot, err := bootTime()
	return moment{time.Now().Round(0), boot}, err
}

func (m moment) elapsed(now moment) time.Duration {
	return max(now.boot-m.boot, now.wall.Sub(m.wall))
}

func NotifySystemd(message string) error {
	name := os.Getenv("NOTIFY_SOCKET")
	if name == "" {
		return nil
	}
	conn, err := net.DialUnix("unixgram", nil, &net.UnixAddr{Name: name, Net: "unixgram"})
	if err != nil {
		return err
	}
	defer conn.Close()
	_ = conn.SetWriteDeadline(time.Now().Add(time.Second))
	_, err = conn.Write([]byte(message))
	return err
}

func serveMarker(runtime string) string { return filepath.Join(runtime, "serving") }

func removeMarker(runtime string) error {
	err := os.Remove(serveMarker(runtime))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	return err
}

func termMarker(database string) string { return database + ".ha-term" }

func WriteDatabaseTerm(database string, term uint64) error {
	data, err := json.Marshal(term)
	if err != nil {
		return err
	}
	return replaceFileMode(termMarker(database), data, 0644)
}

func readTerm(database string) uint64 {
	var term uint64
	_ = readLocalJSON(termMarker(database), &term)
	return term
}

func readLocalJSON(path string, value any) error {
	data, err := readLimitedFile(path, configLimit)
	if err != nil {
		return err
	}
	return json.Unmarshal(data, value)
}

func writeLocalJSON(path string, value any) error {
	return writeJSON(path, value)
}
