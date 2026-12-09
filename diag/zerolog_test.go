// Copyright (C) 2025  T-Force I/O
//
// This program is free software: you can redistribute it and/or modify
// it under the terms of the GNU General Public License as published by
// the Free Software Foundation, either version 3 of the License, or
// (at your option) any later version.
//
// This program is distributed in the hope that it will be useful,
// but WITHOUT ANY WARRANTY; without even the implied warranty of
// MERCHANTABILITY or FITNESS FOR A PARTICULAR PURPOSE.  See the
// GNU General Public License for more details.
//
// You should have received a copy of the GNU General Public License
// along with this program.  If not, see <https://www.gnu.org/licenses/>.

package diag

import (
	"testing"

	"github.com/rs/zerolog"
	"github.com/tforceaio/tf-unifiler/config"
)

func TestResolveLevel(t *testing.T) {
	tests := []struct {
		name string
		cfg  *config.RootConfig
		want zerolog.Level
	}{
		{"falls back to info without config", nil, zerolog.InfoLevel},
		{"falls back to info without logger section", &config.RootConfig{}, zerolog.InfoLevel},
		{"falls back to info when level is empty", withLevel(""), zerolog.InfoLevel},
		{"falls back to info when level is numeric no-level", withLevel("6"), zerolog.InfoLevel},
		{"falls back to info when level is unknown", withLevel("bogus"), zerolog.InfoLevel},
		{"uses configured level", withLevel("debug"), zerolog.DebugLevel},
		{"uses configured level case-insensitively", withLevel("WARN"), zerolog.WarnLevel},
		{"keeps logging off when disabled explicitly", withLevel("disabled"), zerolog.Disabled},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := resolveLevel(tt.cfg)

			if got != tt.want {
				t.Errorf("Wrong level. Expected '%s' Actual '%s'", tt.want, got)
			}
		})
	}
}

func withLevel(level string) *config.RootConfig {
	return &config.RootConfig{Logger: &config.LoggerConfig{Level: level}}
}
