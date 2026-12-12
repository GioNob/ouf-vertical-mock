"""Build the same test driver twice. No checkout, Docker daemon or external listeners."""
import io
import os
from pathlib import Path
import shutil
import subprocess
import tempfile
import zipfile

BASE = "990b3a7384bdcaee4a0b1b21e322905cafa17ee2"
repo = Path(__file__).resolve().parents[1]
env = {k: v for k, v in os.environ.items() if not k.startswith("OUF_MOCK_")}
env.update(GOPROXY="off", GOTOOLCHAIN="local", GOFLAGS="", GOWORK="off", CGO_ENABLED="0")
with tempfile.TemporaryDirectory() as work:
    tmp = Path(work)
    prior = tmp / "prior"
    prior.mkdir()
    raw = subprocess.check_output(["git", "archive", "--format=zip", BASE, "go.mod", "*.go"], cwd=repo)
    with zipfile.ZipFile(io.BytesIO(raw)) as z:
        for entry in z.namelist():
            if "/" not in entry and not entry.endswith("_test.go") and entry.endswith((".go", ".mod")):
                (prior / entry).write_bytes(z.read(entry))
    shutil.copyfile(repo / "schema_return_test.go", prior / "schema_return_test.go")
    for name in ("sportelli", "recapiti"):
        shutil.copy(repo / "examples" / f"domain-v5-{name}.json", tmp)
    for folder, executable in ((prior, "baseline.exe"), (repo, "candidate.exe")):
        subprocess.run(["go", "test", "-buildvcs=false", "-c", "-o", tmp / executable, "."],
                       cwd=folder, env=env, check=True)
    for stage in ("prepare", "candidate", "return"):
        binary = "candidate.exe" if stage == "candidate" else "baseline.exe"
        subprocess.run([tmp / binary, "-test.v", "-test.run=^TestSchemaReturn$",
                        "-schema-return-dir", str(tmp), "-schema-return-stage", stage],
                       cwd=tmp, env=env, check=True)
