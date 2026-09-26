// Package cryptox 使用 AES-256-GCM 对邮箱账号密码/授权码进行本地加密。
package cryptox

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"errors"
	"io"
	"os"
	"path/filepath"
)

// Cipher 持有主密钥，负责加解密。
type Cipher struct {
	aead cipher.AEAD
}

// LoadOrCreate 从 dir/key.secret 读取 32 字节主密钥；不存在则随机生成并写入。
func LoadOrCreate(dir string) (*Cipher, error) {
	keyPath := filepath.Join(dir, "key.secret")

	key, err := os.ReadFile(keyPath)
	if err != nil {
		if !errors.Is(err, os.ErrNotExist) {
			return nil, err
		}
		key = make([]byte, 32)
		if _, err := io.ReadFull(rand.Reader, key); err != nil {
			return nil, err
		}
		if err := os.WriteFile(keyPath, key, 0o600); err != nil {
			return nil, err
		}
	} else if len(key) != 32 {
		return nil, errors.New("cryptox: invalid master key length")
	}

	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	return &Cipher{aead: aead}, nil
}

// Encrypt 加密明文，返回 nonce 前缀的密文。
func (c *Cipher) Encrypt(plaintext []byte) ([]byte, error) {
	nonce := make([]byte, c.aead.NonceSize())
	if _, err := io.ReadFull(rand.Reader, nonce); err != nil {
		return nil, err
	}
	return c.aead.Seal(nonce, nonce, plaintext, nil), nil
}

// Decrypt 解密 Encrypt 产生的数据。
func (c *Cipher) Decrypt(blob []byte) ([]byte, error) {
	ns := c.aead.NonceSize()
	if len(blob) < ns {
		return nil, errors.New("cryptox: ciphertext too short")
	}
	nonce, ciphertext := blob[:ns], blob[ns:]
	return c.aead.Open(nil, nonce, ciphertext, nil)
}
