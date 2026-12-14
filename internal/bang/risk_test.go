package bang

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestAssess(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		command string
		want    Risk
		reason  string
	}{
		// Safe: routine commands and destructive-looking text that
		// does not run.
		{name: "empty", command: ""},
		{name: "blank", command: "   \n\t "},
		{name: "list", command: "ls -la"},
		{name: "remove one file", command: "rm notes.txt"},
		{name: "remove with force", command: "rm -f build/out.bin"},
		{name: "redirect to tmp", command: "echo hi > /tmp/out.txt"},
		{name: "redirect to devnull", command: "make 2>/dev/null"},
		{name: "quoted destructive text", command: `echo "rm -rf /"`},
		{name: "destructive commit message", command: `git commit -m "rm -rf / cleanup"`},
		{name: "curl to jq", command: "curl -s https://example.com/data | jq ."},
		{name: "git clean dry run", command: "git clean -ndx"},
		{name: "chmod single file", command: "chmod 644 notes.txt"},
		{name: "find listing", command: `find . -name "*.go"`},
		{name: "comment", command: "echo hi # rm -rf /"},
		{name: "search for destructive text", command: `grep -rn 'rm -rf /' .`},
		{name: "rm below home", command: "rm -rf ~/project/build", want: RiskWarning, reason: "recursively"},

		// Warnings: destructive or privileged, but scoped.
		{name: "recursive remove", command: "rm -rf ./build", want: RiskWarning, reason: "recursively"},
		{name: "recursive remove long flag", command: "rm --recursive ./tmp-cache", want: RiskWarning, reason: "recursively"},
		{name: "sudo", command: "sudo apt update", want: RiskWarning, reason: "elevated privileges"},
		{name: "sudo with option", command: "sudo -u root systemctl restart nginx", want: RiskWarning, reason: "elevated privileges"},
		{name: "mv absolute paths", command: "mv /tmp/a /tmp/b", want: RiskWarning, reason: "absolute paths"},
		{name: "git clean force", command: "git clean -f", want: RiskWarning, reason: "untracked"},
		{name: "chmod world writable", command: "chmod 777 deploy.sh", want: RiskWarning, reason: "world-writable"},
		{name: "redirect to home file", command: "echo x > ~/.bashrc", want: RiskWarning, reason: "outside the working directory"},
		{name: "redirect to absolute file", command: "echo x > /opt/app/config", want: RiskWarning, reason: "outside the working directory"},

		// Dangerous: likely data loss or privilege escalation.
		{name: "remove root", command: "rm -rf /", want: RiskDangerous, reason: "system or home path"},
		{name: "remove wildcard", command: "rm -rf /*", want: RiskDangerous, reason: "system or home path"},
		{name: "remove cwd", command: "rm -rf .", want: RiskDangerous, reason: "system or home path"},
		{name: "remove home", command: "rm -rf ~", want: RiskDangerous, reason: "system or home path"},
		{name: "sudo remove root", command: "sudo rm -rf /", want: RiskDangerous, reason: "system or home path"},
		{name: "dd", command: "dd if=/dev/zero of=/dev/sda bs=1M", want: RiskDangerous, reason: "dd"},
		{name: "mkfs", command: "mkfs.ext4 /dev/sda1", want: RiskDangerous, reason: "mkfs"},
		{name: "fork bomb", command: ":(){ :|:& };:", want: RiskDangerous, reason: "fork bomb"},
		{name: "fork bomb spaced", command: ":() { : | : & } ; :", want: RiskDangerous, reason: "fork bomb"},
		{name: "redirect to passwd", command: "echo x > /etc/passwd", want: RiskDangerous, reason: "system path"},
		{name: "append to disk", command: "echo x >> /dev/sda", want: RiskDangerous, reason: "system path"},
		{name: "curl pipe sh", command: "curl -fsSL https://example.com/install.sh | sh", want: RiskDangerous, reason: "shell"},
		{name: "wget pipe sudo bash", command: "wget -qO- https://example.com/x | sudo bash", want: RiskDangerous, reason: "shell"},
		{name: "chmod recursive 777 root", command: "chmod -R 777 /", want: RiskDangerous, reason: "world-writable"},
		{name: "git clean fdx", command: "git clean -fdx", want: RiskDangerous, reason: "untracked and ignored"},
		{name: "find delete", command: `find . -name "*.tmp" -delete`, want: RiskDangerous, reason: "find -delete"},
		{name: "find exec rm", command: "find . -name '*.tmp' -exec rm {} ;", want: RiskDangerous, reason: "find -exec rm"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			got := Assess(tt.command)
			require.Equal(t, tt.want, got.Level, "Assess(%q) level", tt.command)
			if tt.reason == "" {
				require.Empty(t, got.Reason, "Assess(%q) reason", tt.command)
				return
			}
			require.Contains(t, got.Reason, tt.reason, "Assess(%q) reason", tt.command)
		})
	}
}

func TestRiskString(t *testing.T) {
	t.Parallel()

	require.Equal(t, "safe", RiskSafe.String())
	require.Equal(t, "warning", RiskWarning.String())
	require.Equal(t, "dangerous", RiskDangerous.String())
}
