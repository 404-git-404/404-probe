package ha

import (
	"bytes"
	"compress/flate"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net"
	"strings"

	"filippo.io/age"
)

const (
	joinCodePrefix = "404HA1-"
	joinCodeLimit  = 3500
)

// joinCode carries everything a standby needs. It is a password: it is only
// ever shown on the terminal and typed back, never stored or logged.
type joinCode struct {
	Release     string `json:"release"`
	Endpoint    string `json:"endpoint"`
	Bucket      string `json:"bucket"`
	Prefix      string `json:"prefix"`
	AccessKey   string `json:"access_key"`
	SecretKey   string `json:"secret_key"`
	Identity    string `json:"identity"`
	Origin      string `json:"origin"`
	Listen      string `json:"listen"`
	Primary     string `json:"primary"`
	TunnelID    string `json:"tunnel_id,omitempty"`
	TunnelToken string `json:"tunnel_token,omitempty"`
}

var (
	errJoinCodeDamaged = errors.New("加入码不完整或有错，请在主机上运行 404-probe-install ha join-code，整行复制")
	errJoinCodeFormat  = errors.New("这不是本版本认识的加入码，请让两台机器使用相同版本")
)

func (c joinCode) valid() bool {
	_, err := age.ParseX25519Identity(c.Identity)
	_, _, listenErr := net.SplitHostPort(c.Listen)
	return err == nil && listenErr == nil && c.Release != "" && c.Endpoint != "" && c.Bucket != "" && c.Prefix != "" &&
		c.AccessKey != "" && c.SecretKey != "" && validateOrigin(c.Origin) == nil && c.Origin != "" && nodeName.MatchString(c.Primary) &&
		!strings.ContainsAny(c.Listen+c.Origin+c.TunnelToken+c.TunnelID, " \t\r\n\"'\\$%")
}

func (c joinCode) encode() (string, error) {
	raw, err := json.Marshal(c)
	if err != nil {
		return "", err
	}
	var packed bytes.Buffer
	w, err := flate.NewWriter(&packed, flate.BestCompression)
	if err != nil {
		return "", err
	}
	_, writeErr := w.Write(raw)
	if err := errors.Join(writeErr, w.Close()); err != nil {
		return "", err
	}
	body := base64.RawURLEncoding.EncodeToString(packed.Bytes())
	line := joinCodePrefix + body + "." + digest([]byte(body))[:12]
	if len(line) > joinCodeLimit {
		return "", errors.New("加入码过长，请缩短 R2 前缀")
	}
	return line, nil
}

func decodeJoinCode(line string) (joinCode, error) {
	var c joinCode
	line = strings.TrimSpace(line)
	if !strings.HasPrefix(line, joinCodePrefix) {
		if strings.HasPrefix(line, "404HA") {
			return c, errJoinCodeFormat
		}
		return c, errJoinCodeDamaged
	}
	body, sum, found := strings.Cut(strings.TrimPrefix(line, joinCodePrefix), ".")
	if !found || len(line) > joinCodeLimit || sum != digest([]byte(body))[:12] {
		return c, errJoinCodeDamaged
	}
	packed, err := base64.RawURLEncoding.DecodeString(body)
	if err != nil {
		return c, errJoinCodeDamaged
	}
	r := flate.NewReader(bytes.NewReader(packed))
	defer r.Close()
	raw, err := readLimited(r, 16<<10)
	if err != nil {
		return c, errJoinCodeDamaged
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if decoder.Decode(&c) != nil || decoder.Decode(new(any)) != io.EOF || !c.valid() {
		return joinCode{}, errJoinCodeDamaged
	}
	return c, nil
}
