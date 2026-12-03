//go:build !disable_api
// +build !disable_api

package cmd

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestParseRepoURL(t *testing.T) {
	tests := []struct {
		name    string
		in      string
		want    string
		wantErr bool
	}{
		{
			name: "no trailing slash",
			in:   "https://repo.linglong.dev",
			want: "https://repo.linglong.dev",
		},
		{
			name: "trailing slash",
			in:   "http://10.0.32.49:8889/",
			want: "http://10.0.32.49:8889",
		},
		{
			name: "multiple trailing slashes",
			in:   "http://10.0.32.49:8889///",
			want: "http://10.0.32.49:8889",
		},
		{
			name: "path prefix is preserved",
			in:   "https://example.com/linglong/",
			want: "https://example.com/linglong",
		},
		{
			name: "credentials are preserved",
			in:   "http://user:pass@127.0.0.1:8889/",
			want: "http://user:pass@127.0.0.1:8889",
		},
		{
			name: "surrounding spaces are trimmed",
			in:   " https://example.com/ ",
			want: "https://example.com",
		},
		{
			name:    "empty url",
			in:      "",
			wantErr: true,
		},
		{
			name:    "unsupported scheme",
			in:      "ftp://example.com",
			wantErr: true,
		},
		{
			name:    "missing host",
			in:      "http://",
			wantErr: true,
		},
		{
			name:    "invalid url",
			in:      "://example.com",
			wantErr: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			u, err := parseRepoURL(tt.in)
			if tt.wantErr {
				require.Error(t, err)
				return
			}
			require.NoError(t, err)
			require.Equal(t, tt.want, u.String())
		})
	}
}
