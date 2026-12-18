package keys_test

import (
	"encoding/hex"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/seha-framework/seha-core-go/auth/keys"

	"github.com/seha-framework/seha-core-go/internal/repotest"
)

var labels = []string{"refresh", "csrf", "page-csrf", "page-session"}

// TestRingAcrossCores: the PHP and Python cores read the same key ring and
// derive the same keys, so tokens and cookies of one gateway hold on another.
func TestRingAcrossCores(t *testing.T) {
	repotest.Root(t)
	dir := filepath.Join(t.TempDir(), "keys")
	if _, _, err := keys.Rotate(dir, time.Now()); err != nil {
		t.Fatal(err)
	}
	ring, err := keys.Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{ring.Active().ID, hex.EncodeToString(ring.Active().Public)}
	for _, l := range labels {
		want = append(want, hex.EncodeToString(ring.Derive(l)))
	}
	cores, _ := filepath.Abs("../../..")
	list := `["` + strings.Join(labels, `","`) + `"]`
	runs := map[string][]string{
		"php": {"php", "-r", `require $argv[1] . "/php/src/autoload.php"; $r = Seha\Auth\Keys::load($argv[2]);
[$kid] = $r->active(); echo $kid, "\n", bin2hex($r->publicKey($kid)), "\n";
foreach (` + list + ` as $l) { echo bin2hex($r->derive($l)), "\n"; }`, cores, dir},
		"python3": {"python3", "-c", `import sys; sys.path.insert(0, sys.argv[1] + "/python")
from seha.keys import Keys
r = Keys.load(sys.argv[2]); kid, _ = r.active(); print(kid); print(r.public_key(kid).hex())
for l in ` + list + `: print(r.derive(l).hex())`, cores, dir},
	}
	for name, cmd := range runs {
		if _, err := exec.LookPath(cmd[0]); err != nil {
			t.Logf("%s missing: skipped", name)
			continue
		}
		out, err := exec.Command(cmd[0], cmd[1:]...).CombinedOutput()
		if err != nil {
			t.Fatalf("%s: %v\n%s", name, err, out)
		}
		got := strings.Fields(string(out))
		if strings.Join(got, " ") != strings.Join(want, " ") {
			t.Errorf("%s differs:\n got  %v\n want %v", name, got, want)
		}
	}
}
