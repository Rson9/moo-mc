package wecom

import (
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha1"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"sort"
	"strings"
)

// Crypt implements official Enterprise WeChat (WeCom) WXBizMsgCrypt (AES-256-CBC + PKCS#7 + SHA1).
type Crypt struct {
	Token  string
	CorpID string
	AESKey []byte
}

func NewCrypt(token, encodingAESKey, corpID string) (*Crypt, error) {
	if token == "" || encodingAESKey == "" || corpID == "" {
		return nil, errors.New("wecom crypt requires token, encodingAESKey, corpID")
	}
	key, err := base64.StdEncoding.DecodeString(encodingAESKey + "=")
	if err != nil || len(key) != 32 {
		return nil, errors.New("invalid wecom encodingAESKey (must decode to 32 bytes)")
	}
	return &Crypt{Token: token, CorpID: corpID, AESKey: key}, nil
}

func (c *Crypt) Signature(timestamp, nonce, encrypted string) string {
	parts := []string{c.Token, timestamp, nonce, encrypted}
	sort.Strings(parts)
	sum := sha1.Sum([]byte(strings.Join(parts, "")))
	return hex.EncodeToString(sum[:])
}

func (c *Crypt) Verify(signature, timestamp, nonce, encrypted string) bool {
	return signature != "" && c.Signature(timestamp, nonce, encrypted) == signature
}

func (c *Crypt) Decrypt(encryptedBase64 string) ([]byte, error) {
	ciphertext, err := base64.StdEncoding.DecodeString(encryptedBase64)
	if err != nil {
		return nil, err
	}
	block, err := aes.NewCipher(c.AESKey)
	if err != nil {
		return nil, err
	}
	if len(ciphertext) < aes.BlockSize || len(ciphertext)%aes.BlockSize != 0 {
		return nil, errors.New("invalid ciphertext length")
	}
	plain := make([]byte, len(ciphertext))
	cipher.NewCBCDecrypter(block, c.AESKey[:16]).CryptBlocks(plain, ciphertext)

	// Remove PKCS#7 padding (32-byte block padding in WeCom)
	pad := int(plain[len(plain)-1])
	if pad < 1 || pad > 32 || pad > len(plain) {
		return nil, errors.New("invalid PKCS7 padding")
	}
	plain = plain[:len(plain)-pad]
	if len(plain) < 20 {
		return nil, errors.New("decrypted payload too short")
	}
	msgLen := int(binary.BigEndian.Uint32(plain[16:20]))
	if msgLen < 0 || 20+msgLen > len(plain) {
		return nil, errors.New("invalid message length")
	}
	msg := plain[20 : 20+msgLen]
	corpID := string(plain[20+msgLen:])
	if corpID != c.CorpID {
		return nil, errors.New("corpID mismatch")
	}
	return msg, nil
}

func (c *Crypt) Encrypt(msg []byte) (string, error) {
	var rand16 [16]byte
	if _, err := rand.Read(rand16[:]); err != nil {
		return "", err
	}
	var lenBuf [4]byte
	binary.BigEndian.PutUint32(lenBuf[:], uint32(len(msg)))

	var buf bytes.Buffer
	buf.Write(rand16[:])
	buf.Write(lenBuf[:])
	buf.Write(msg)
	buf.WriteString(c.CorpID)

	const blockSize = 32
	pad := blockSize - (buf.Len() % blockSize)
	if pad == 0 {
		pad = blockSize
	}
	buf.Write(bytes.Repeat([]byte{byte(pad)}, pad))

	block, err := aes.NewCipher(c.AESKey)
	if err != nil {
		return "", err
	}
	plain := buf.Bytes()
	ciphertext := make([]byte, len(plain))
	cipher.NewCBCEncrypter(block, c.AESKey[:16]).CryptBlocks(ciphertext, plain)
	return base64.StdEncoding.EncodeToString(ciphertext), nil
}
