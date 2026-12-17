//go:build !darwin

package remote

import "context"

func startMDNSAdvertiser(int, string) (MDNSAdvertiser, error) {
	return nil, ErrMDNSUnsupported
}

func browseMDNS(context.Context) ([]MDNSService, error) {
	return nil, ErrMDNSUnsupported
}
