import os
from pathlib import Path
import shutil
import subprocess
import tempfile
import unittest


def fake_tools(root):
    (root / "input.mp4").touch()
    ffmpeg = root / "ffmpeg"
    ffmpeg.write_text('#!/bin/bash\nfor arg in "$@"; do if [ "$arg" = "-y" ]; then touch "$previous"; fi; previous="$arg"; done\n')
    encoder = root / "encoder"
    encoder.write_text("""#!/bin/bash
for arg in "$@"; do
    if [ "$previous" = "-o" ]; then output="$arg"; fi
    previous="$arg"
done
echo "$(basename "$output") $*" >> "$ENCODER_LOG"
touch "$output"
if [ -f "$FAIL_MARKER" ] && [[ "$output" == *-590.ivf ]]; then exit 1; fi
""")
    ffmpeg.chmod(0o755)
    encoder.chmod(0o755)
    return encoder


def encoder_args(log, name):
    for line in log.read_text().splitlines():
        output, *args = line.split()
        if output == name:
            return dict(arg.split("=", 1) for arg in args if arg.startswith("--") and "=" in arg), args
    raise AssertionError(f"{name} was not encoded")


@unittest.skipUnless(os.name == "posix" and shutil.which("bash"), "fixture generator runs on Linux")
class FixtureGenerationTests(unittest.TestCase):
    def test_encoder_flags_follow_chromium(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            encoder = fake_tools(root)
            log = root / "encoder.log"
            env = dict(os.environ, PATH=f"{root}:{os.environ['PATH']}",
                       VP9_SVC_ENCODER=str(encoder), SVC_ENCODER_JOBS="2", FAIL_MARKER=str(root / "none"),
                       ENCODER_LOG=str(log))
            script = Path(__file__).with_name("generate-svc-ivf.sh").resolve()
            command = ["bash", str(script), str(root / "input.mp4"), str(root / "video.ivf"),
                       "30", "3500", str(root / "ladder")]
            finished = subprocess.run(command, env=env, capture_output=True)
            self.assertEqual(finished.returncode, 0, finished.stderr.decode())
            flags, args = encoder_args(log, "recording.ivf")
            self.assertEqual(flags["--target-bitrate"], "3500")
            self.assertEqual(flags["--bitrates"], "138,180,257,474,618,879,1276,1662,2364")
            self.assertIn("--aqmode=1", args)
            flags, args = encoder_args(log, "video-550.ivf")
            self.assertEqual(flags["--target-bitrate"], "550")
            self.assertEqual(flags["--bitrates"], "105,137,195,191,249,355")
            self.assertIn("--aqmode=1", args)
            flags, _ = encoder_args(log, "video-1430.ivf")
            self.assertEqual(flags["--bitrates"], "126,164,234,229,298,425,416,542,772")
            flags, _ = encoder_args(log, "video-720p-2084.ivf")
            self.assertEqual(flags["--bitrates"], "76,99,142,225,293,418,822,1071,1524")
            low = subprocess.run(["bash", str(script), str(root / "input.mp4"), str(root / "low.ivf"), "30", "1400"],
                                 env=env, capture_output=True)
            self.assertNotEqual(low.returncode, 0)
            self.assertIn(b"1425 kbps", low.stderr)

    def test_failed_and_partial_ladders_are_rebuilt(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            encoder = fake_tools(root)
            marker = root / "fail"
            marker.touch()
            env = dict(os.environ, PATH=f"{root}:{os.environ['PATH']}",
                       VP9_SVC_ENCODER=str(encoder), SVC_ENCODER_JOBS="2", FAIL_MARKER=str(marker),
                       ENCODER_LOG=str(root / "encoder.log"))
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
