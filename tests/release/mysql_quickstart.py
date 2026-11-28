"""Run each README's MySQL quick start as a consumer of the published module."""

import os
from pathlib import Path
import re
import subprocess
import tempfile


root = Path(__file__).resolve().parents[2]
env = dict(os.environ, GOWORK="off", CGO_ENABLED="0")
for name in ("README.md", "README.zh-CN.md"):
    readme = (root / name).read_text(encoding="utf-8")
    install = re.search(r"^```bash\ngo get (\S+)\n```$", readme, re.MULTILINE)
    if not install:
        raise SystemExit(f"{name}: missing installation command")
    example = re.search(r"^```go\n(.*?)\n```", readme[install.end():], re.MULTILINE | re.DOTALL)
    if not example:
        raise SystemExit(f"{name}: missing quick-start program")
    with tempfile.TemporaryDirectory() as directory:
        subprocess.run(["go", "mod", "init", "example.org/quickstart"], cwd=directory, env=env, check=True)
        subprocess.run(["go", "get", install[1]], cwd=directory, env=env, check=True)
        release_tag = os.environ.get("RELEASE_TAG")
        if release_tag:
            version = subprocess.check_output(
                ["go", "list", "-m", "-f", "{{.Version}}", "github.com/mgtv-tech/sql-gunyu"],
                cwd=directory, env=env, text=True,
            ).strip()
            if version != release_tag:
                raise SystemExit(f"{name}: installed {version}, expected {release_tag}")
        Path(directory, "main.go").write_text(example[1] + "\n", encoding="utf-8")
        output = subprocess.check_output(["go", "run", "."], cwd=directory, env=env, text=True)
        if not output.startswith("[CRITICAL] WHERE_COMPARE_NULL: "):
            raise SystemExit(f"{name}: unexpected diagnostic {output!r}")
        print(f"{name}: {output.strip()}")
