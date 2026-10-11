// Package sasl 提供 XOAUTH2 SASL 认证实现（go-sasl 未内置）。
package sasl

import (
	"fmt"

	"github.com/emersion/go-sasl"
)

// Xoauth2Client 实现 SASL XOAUTH2 机制。
type Xoauth2Client struct {
	Username string
	Token    string
}

// Start 返回机制名与初始响应。
func (c *Xoauth2Client) Start() (mech string, ir []byte, err error) {
	mech = "XOAUTH2"
	ir = []byte(fmt.Sprintf("user=%s\x01auth=Bearer %s\x01\x01", c.Username, c.Token))
	return
}

// Next 空实现（XOAUTH2 无后续步骤）。
func (c *Xoauth2Client) Next(challenge []byte) (response []byte, err error) {
	if len(challenge) > 0 {
		return nil, fmt.Errorf("unexpected challenge: %s", challenge)
	}
	return nil, nil
}

var _ sasl.Client = (*Xoauth2Client)(nil)
