package rpc

import (
	"bufio"
	"io"
)

// ReadBoundedLine 从流式连接中读取一行以换行结尾的字节（不含结尾 \r\n），
// 若单行超过 maxBytes 立即返回 io.ErrShortBuffer，防止异常或受损对端持续不换行导致内存无限增长。
func ReadBoundedLine(r *bufio.Reader, maxBytes int) ([]byte, error) {
	if maxBytes <= 0 {
		return nil, io.ErrShortBuffer
	}
	var out []byte
	for {
		frag, isPrefix, err := r.ReadLine()
		if err != nil {
			return nil, err
		}
		if len(out)+len(frag) > maxBytes {
			return nil, io.ErrShortBuffer
		}
		out = append(out, frag...)
		if !isPrefix {
			return out, nil
		}
	}
}
