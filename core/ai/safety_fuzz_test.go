package ai

import "testing"

func FuzzSafetyAST(f *testing.F) {
	seeds := []string{
		"",
		"ls -la",
		"cat /var/log/nginx/error.log 2>&1 | tail -n 30",
		"cat /var/log/syslog 2>/dev/null | grep -i error",
		"echo ok & rm -rf /tmp/test",
		"echo x 1>/etc/cron.d/pwn",
		"cat <(rm -rf /)",
		`if true; then rm -rf /; fi`,
		`for d in / /tmp; do rm -rf "$d"; done`,
		`{ shutdown -h now; }`,
		`(dd if=/dev/zero of=/dev/sda)`,
		`$'\x72m' -rf /`,
		"echo '$(rm -rf /)'",
		"echo \"$(rm -rf /)\"",
		"uname -a \\\n && df -h",
		"(((((unclosed",
		"echo 'unclosed",
		`echo "unclosed`,
		"del /s /q C:\\Windows",
	}
	for _, s := range seeds {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, cmd string) {
		_, _ = parseBashScript(cmd)
		d1 := IsDangerousCommand(cmd)
		d2 := IsDangerousExecCommand(cmd)
		ro := IsReadOnlyProbeCommand(cmd)
		_ = BaseCommandProgram(cmd)
		_ = IsSensitiveWritePath(cmd)
		if (d1 || d2) && ro {
			t.Fatalf("safety invariant violated: cmd=%q dangerous=(%v,%v) but readOnly=true", cmd, d1, d2)
		}
	})
}
