package analysis

import "testing"

func TestEnvironmentGPUSummary(t *testing.T) {
	cases := []struct {
		name string
		raw  any
		want string
	}{
		{
			name: "nil value",
			raw:  nil,
			want: "",
		},
		{
			name: "legacy string trimmed",
			raw:  "  Apple M4 Max GPU  ",
			want: "Apple M4 Max GPU",
		},
		{
			name: "nvidia cuda single gpu",
			raw: map[string]any{
				"backend": "cuda",
				"source":  "nvidia-smi",
				"devices": []any{
					map[string]any{"index": 0, "vendor": "nvidia", "name": "NVIDIA GeForce RTX 4090"},
				},
			},
			want: "NVIDIA GeForce RTX 4090",
		},
		{
			name: "nvidia cuda multi identical gpus",
			raw: map[string]any{
				"backend": "cuda",
				"source":  "nvidia-smi",
				"devices": []map[string]any{
					{"index": 0, "vendor": "nvidia", "name": "NVIDIA GeForce RTX 4090"},
					{"index": 1, "vendor": "nvidia", "name": "NVIDIA GeForce RTX 4090"},
				},
			},
			want: "2x NVIDIA GeForce RTX 4090",
		},
		{
			name: "heterogeneous gpus preserve order",
			raw: map[string]any{
				"backend": "cuda",
				"devices": []any{
					map[string]any{"name": "NVIDIA GeForce RTX 4090"},
					map[string]any{"name": "AMD Radeon RX 7900 XTX"},
				},
			},
			want: "NVIDIA GeForce RTX 4090 + AMD Radeon RX 7900 XTX",
		},
		{
			name: "apple silicon metal observed",
			raw: map[string]any{
				"backend": "metal",
				"status":  "observed",
				"source":  "iokit:IOAccelerator",
				"devices": []any{
					map[string]any{"vendor": "apple", "name": "Apple M4 Max", "metal_supported": true},
				},
			},
			want: "Apple M4 Max",
		},
		{
			name: "device fallback model and chipset keys",
			raw: map[string]any{
				"backend": "hip",
				"devices": []any{
					map[string]any{"name": "   ", "model": "AMD Radeon RX 7900 XTX"},
					map[string]any{"chipset": "AMD Radeon 780M"},
				},
			},
			want: "AMD Radeon RX 7900 XTX + AMD Radeon 780M",
		},
		{
			name: "not_used backend ignored",
			raw: map[string]any{
				"backend": "not_used",
				"reason":  "cpu_only_scope",
				"devices": []any{map[string]any{"name": "Ignored GPU"}},
			},
			want: "",
		},
		{
			name: "not_observed backend ignored",
			raw: map[string]any{
				"backend": "not_observed",
				"reason":  "backend_requires_service_binding",
			},
			want: "",
		},
		{
			name: "none backend ignored",
			raw: map[string]any{
				"backend": "none",
				"devices": []any{map[string]any{"name": "Ignored GPU"}},
			},
			want: "",
		},
		{
			name: "unavailable status ignored",
			raw: map[string]any{
				"status":  "unavailable",
				"reason":  "nvidia_smi_not_found",
				"devices": []any{map[string]any{"name": "Ignored GPU"}},
			},
			want: "",
		},
		{
			name: "empty devices slice returns empty",
			raw: map[string]any{
				"backend": "cuda",
				"devices": []any{},
			},
			want: "",
		},
		{
			name: "non-map slice or number ignored",
			raw:  []any{"NVIDIA GeForce RTX 4090"},
			want: "",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := EnvironmentGPUSummary(tc.raw); got != tc.want {
				t.Fatalf("EnvironmentGPUSummary(%#v) = %q, want %q", tc.raw, got, tc.want)
			}
		})
	}
}
