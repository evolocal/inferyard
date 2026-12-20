package redaction

import "testing"

func TestRedactLocalPathsWithGenericOSHomePatterns(t *testing.T) {
	tests := []struct {
		name string
		home string
		in   string
		want string
	}{
		{
			name: "empty",
			home: "/Users/alice",
			in:   "",
			want: "",
		},
		{
			name: "macos_current_and_other_users",
			home: "/Users/alice",
			in:   "model=/Users/alice/.inferyard/models/qwen.gguf other=/Users/bob.smith/logs/run.log",
			want: "model=~/.inferyard/models/qwen.gguf other=~/logs/run.log",
		},
		{
			name: "linux_home_and_path_list",
			home: "/home/runner",
			in:   "PATH=/home/runner/.local/bin:/home/dev-1/bin HOME=/home/dev-1",
			want: "PATH=~/.local/bin:~/bin HOME=~",
		},
		{
			name: "windows_backslash_escaped_and_forward_slash",
			home: `C:\Users\Alice Smith`,
			in:   `dir=C:\Users\Alice Smith\AppData\Local\InferYard other=D:\Users\bob\models\m.gguf json="C:\\Users\\carol\\cache\\x" fwd=C:/Users/dave/work/a.gguf`,
			want: `dir=~\AppData\Local\InferYard other=~\models\m.gguf json="~\\cache\\x" fwd=~/work/a.gguf`,
		},
		{
			name: "windows_case_insensitive_home_variant",
			home: `C:\Users\Alice`,
			in:   `c:\users\alice\logs\app.log C:/USERS/ALICE/bin/tool.exe`,
			want: `~\logs\app.log ~/bin/tool.exe`,
		},
		{
			name: "windows_spaced_usernames_generic_backslash_escaped_and_slash",
			home: "/Users/alice",
			in:   `open "C:\Users\Sample Example\models\x.gguf" failed json="C:\\Users\\Sample Example\\models\\x.gguf" fwd=C:/Users/Sample Example/models/x.gguf multi="D:\Users\First Middle Last\sub dir\a.gguf"`,
			want: `open "~\models\x.gguf" failed json="~\\models\\x.gguf" fwd=~/models/x.gguf multi="~\sub dir\a.gguf"`,
		},
		{
			name: "windows_apostrophe_usernames_and_single_quote_safety",
			home: "/Users/alice",
			in:   "bs=C:\\Users\\Pat O'Neil\\models\\x.gguf esc=\"C:\\\\Users\\\\Pat O'Neil\\\\models\\\\x.gguf\" fwd=C:/Users/Pat O'Neil/models/x.gguf single=C:\\Users\\O'Neil\\models\\x.gguf quoted='C:\\Users\\Pat O'Neil\\models\\x.gguf' alice_q='C:\\Users\\alice\\models\\x.gguf' home is 'C:\\Users\\alice' and done next 'C:\\Users\\alice' 'C:\\Users\\bob\\x'",
			want: "bs=~\\models\\x.gguf esc=\"~\\\\models\\\\x.gguf\" fwd=~/models/x.gguf single=~\\models\\x.gguf quoted='~\\models\\x.gguf' alice_q='~\\models\\x.gguf' home is '~' and done next '~' '~\\x'",
		},
		{
			name: "windows_single_word_home_without_separator_preserves_trailing_prose",
			home: "/Users/alice",
			in:   "home is C:\\Users\\alice and done\nnext \"C:\\Users\\alice\" and \"C:\\Users\\Sample Example\\models\\x.gguf\"\nother C:\\Users\\bob and log is D:\\Temp\\a.log",
			want: "home is ~ and done\nnext \"~\" and \"~\\models\\x.gguf\"\nother ~ and log is D:\\Temp\\a.log",
		},
		{
			name: "custom_home_directory_with_boundary_safety",
			home: "/opt/accounts/xd",
			in:   "hit=/opt/accounts/xd/workspace miss=/opt/accounts/xd2/workspace bare=/opt/accounts/xd",
			want: "hit=~/workspace miss=/opt/accounts/xd2/workspace bare=~",
		},
		{
			name: "preserves_web_urls_while_redacting_file_urls",
			home: "/Users/alice",
			in:   "web=https://example.com/Users/alice/repo https://example.com/home/bob/doc file=file:///Users/bob/model.gguf",
			want: "web=https://example.com/Users/alice/repo https://example.com/home/bob/doc file=file://~/model.gguf",
		},
		{
			name: "root_home_ignored_safely",
			home: "/",
			in:   "/usr/local/bin/inferyard",
			want: "/usr/local/bin/inferyard",
		},
		{
			name: "unicode_case_fold_expansion_safe",
			home: `C:\Users\Alice`,
			in:   `prefix=ȺȺȺ path=c:\users\alice\models\m.gguf tail=Ⱥ`,
			want: `prefix=ȺȺȺ path=~\models\m.gguf tail=Ⱥ`,
		},
		{
			name: "unicode_case_fold_target_longer_than_text",
			home: `C:\Users\ⱥ`,
			in:   `C:\USERS\Ⱥ\file`,
			want: `~\file`,
		},
		{
			name: "linux_root_home_boundary_safe",
			home: "/Users/alice",
			in:   "ws=/root/.inferyard/workspace pair=/root:/root bare=/root file=file:///root/m.gguf keep=/rootfs/x /root-dir/x https://example.com/root/x",
			want: "ws=~/.inferyard/workspace pair=~:~ bare=~ file=file://~/m.gguf keep=/rootfs/x /root-dir/x https://example.com/root/x",
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := redactLocalPathsWithHome(tc.in, tc.home); got != tc.want {
				t.Fatalf("got  %q\nwant %q", got, tc.want)
			}
		})
	}
}
