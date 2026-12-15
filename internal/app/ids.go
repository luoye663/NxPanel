// app 包的 ID 生成工具
// 用于生成 request_id、site_id、operation_id 等唯一标识符
package app

import (
	"crypto/rand"
	"encoding/hex"
	"strconv"
	"time"
)

// NewID 生成带前缀的唯一 ID
// 格式：{prefix}_{timestamp_hex}_{random_hex}
// 例如：site_18a3b2f_xxxxxx
func NewID(prefix string) string {
	ts := time.Now().Unix()
	var rnd [4]byte
	if _, err := rand.Read(rnd[:]); err != nil {
		panic("crypto/rand.Read failed: " + err.Error())
	}
	var stack [64]byte
	buf := stack[:0]
	buf = append(buf, prefix...)
	buf = append(buf, '_')
	buf = strconv.AppendInt(buf, ts, 16)
	buf = append(buf, '_')
	var hexRnd [8]byte
	hex.Encode(hexRnd[:], rnd[:])
	buf = append(buf, hexRnd[:]...)
	return string(buf)
}

// NewRequestID 生成请求 ID
func NewRequestID() string {
	return NewID("req")
}

// NewSiteID 生成站点 ID
func NewSiteID() string {
	return NewID("site")
}

// NewOperationID 生成操作 ID
func NewOperationID() string {
	return NewID("op")
}

// NewSessionID 生成会话 ID（更长的随机数）
func NewSessionID() string {
	return newRandomHex32()
}

func NewCSRFToken() string {
	return newRandomHex32()
}

func newRandomHex32() string {
	var b [32]byte
	if _, err := rand.Read(b[:]); err != nil {
		panic("crypto/rand.Read failed: " + err.Error())
	}
	var out [64]byte
	hex.Encode(out[:], b[:])
	return string(out[:])
}
