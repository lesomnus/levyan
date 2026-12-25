package main

import (
	"bytes"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/lesomnus/levyan/cmd"
)

// Both binaries, as a deployment runs them: told to stop by what `docker stop`
// and every orchestrator send as by Ctrl-C, each ends by its own path -- status
// 0, having said that it stops -- and not where it stood.
func TestABinaryStopsWhenItIsToldTo(t *testing.T) {
	x := require.New(t)
	bin := t.TempDir()
	out, err := exec.Command("go", "build", "-o", bin+"/", ".", "../levyan-admin").CombinedOutput()
	x.NoError(err, "%s", out)

	for _, name := range []string{"levyan", "levyan-admin"} {
		for _, sig := range []syscall.Signal{syscall.SIGTERM, syscall.SIGINT} {
			t.Run(name+" "+sig.String(), func(t *testing.T) {
				x := require.New(t)
				dir := t.TempDir()

				// A port nobody else has, given back for the binary to take.
				l, err := net.Listen("tcp", "127.0.0.1:0")
				x.NoError(err)
				at := l.Addr().String()
				x.NoError(l.Close())

				run := func(name string, args ...string) (*exec.Cmd, *bytes.Buffer) {
					c := exec.Command(filepath.Join(bin, name), args...)
					// Nothing of the checkout's: no file is found from here, and
					// no variable of whoever runs this.
					c.Dir = dir
					c.Env = []string{
						"PATH=" + os.Getenv("PATH"), "HOME=" + dir,
						"LEVYAN_DB_DRIVER=sqlite3",
						"LEVYAN_DB_DSN=file:" + filepath.Join(dir, "levyan.db") + "?_pragma=foreign_keys(1)",
						"LEVYAN_WATCH_BROKER=memory", "LEVYAN_SPIN_LEASE=local",
						"LEVYAN_SERVER_ADDR=" + at, "LEVYAN_ADMIN_ADDR=" + at,
						"LEVYAN_ADMIN_KEYS=alice=alice-has-a-key-of-thirty-two-characters-or-more",
					}
					said := &bytes.Buffer{}
					c.Stdout, c.Stderr = said, said
					return c, said
				}
				m, said := run("levyan", "migrate")
				x.NoError(m.Run(), "%s", said)

				c, said := run(name, "serve")
				x.NoError(c.Start())
				ended := make(chan error, 1)
				go func() { ended <- c.Wait() }()
				t.Cleanup(func() { _ = c.Process.Kill() })
				for up := time.Now().Add(30 * time.Second); ; time.Sleep(10 * time.Millisecond) {
					if v, err := net.Dial("tcp", at); err == nil {
						v.Close()
						break
					}
					select {
					case err := <-ended:
						x.FailNow("it did not come up", "%v: %s", err, said)
					default:
					}
					x.True(time.Now().Before(up), "it did not come up in time")
				}

				x.NoError(c.Process.Signal(sig))
				select {
				case err := <-ended:
					x.NoError(err, "it did not end by its own path: %s", said)
				case <-time.After(cmd.Stop.Total() + 2*time.Second):
					x.FailNow("it takes longer to stop than it says it does")
				}
				x.Contains(said.String(), "stopping: what is being answered")
			})
		}
	}
}
