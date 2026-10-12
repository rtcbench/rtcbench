import os
from pathlib import Path
import shutil
import subprocess
import tempfile
import unittest


@unittest.skipUnless(os.name == "posix" and shutil.which("bash"), "fixture generator runs on Linux")
class FixtureGenerationTests(unittest.TestCase):
    def test_failed_and_partial_ladders_are_rebuilt(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            (root / "input.mp4").touch()
            ffmpeg = root / "ffmpeg"
            ffmpeg.write_text('#!/bin/bash\nfor arg in "$@"; do if [ "$arg" = "-y" ]; then touch "$previous"; fi; previous="$arg"; done\n')
            encoder = root / "encoder"
            encoder.write_text("""#!/bin/bash
for arg in "$@"; do
    if [ "$previous" = "-o" ]; then output="$arg"; fi
    previous="$arg"
done
touch "$output"
if [ -f "$FAIL_MARKER" ] && [[ "$output" == *-590.ivf ]]; then exit 1; fi
""")
            ffmpeg.chmod(0o755)
            encoder.chmod(0o755)
            marker = root / "fail"
            marker.touch()
            env = dict(os.environ, PATH=f"{root}:{os.environ['PATH']}",
                       VP9_SVC_ENCODER=str(encoder), SVC_ENCODER_JOBS="2", FAIL_MARKER=str(marker))
            script = Path(__file__).with_name("generate-svc-ivf.sh").resolve()
            command = ["bash", str(script), str(root / "input.mp4"), str(root / "video.ivf"),
                       "30", "3500", str(root / "ladder")]
            (root / "ladder").mkdir()
            (root / "ladder" / "partial.ivf").touch()
            failed = subprocess.run(command, env=env, capture_output=True)
            self.assertNotEqual(failed.returncode, 0)
            self.assertFalse((root / "ladder" / ".complete").exists())
            self.assertEqual(list(root.glob(".ladder-*")), [])
            self.assertEqual(list(root.glob(".svc-*")), [])
            marker.unlink()
            finished = subprocess.run(command, env=env, capture_output=True)
            self.assertEqual(finished.returncode, 0, finished.stderr.decode())
            self.assertTrue((root / "ladder" / ".complete").exists())
            self.assertEqual(len(list((root / "ladder").glob("*.ivf"))), 40)
            cached = subprocess.run(command, env=env, capture_output=True)
            self.assertEqual(cached.returncode, 0)
            self.assertIn(b"exists:", cached.stdout)


if __name__ == "__main__":
    unittest.main()
