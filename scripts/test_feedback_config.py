import pathlib
import sys
import unittest
from unittest.mock import Mock


ROOT = pathlib.Path(__file__).resolve().parents[1]
sys.path.insert(0, str(ROOT / "bench"))

from bench.sfu import start_sfu


class LiveKitFeedbackConfigTests(unittest.TestCase):
    def check_feedback(self, text):
        self.assertIn("  congestion_control:\n    use_send_side_bwe: true\n", text)
        self.assertNotIn("min_channel_capacity", text)

    def test_generated_config_selects_twcc_without_capacity_floor(self):
        ssh = Mock()
        start_sfu(ssh, "192.0.2.8", "livekit")
        ssh.write_remote_file.assert_called_once()
        host, path, config = ssh.write_remote_file.call_args.args
        self.assertEqual(host, "192.0.2.8")
        self.assertEqual(path, "/tmp/bench-livekit.yaml")
        self.assertIn("  node_ip: 192.0.2.8\n", config)
        self.check_feedback(config)
        launches = [call.args[1] for call in ssh.run.call_args_list]
        self.assertTrue(any(f"--config {path}" in command for command in launches))

    def test_docker_and_local_configs_use_same_feedback_policy(self):
        for path in ("docker/livekit/livekit.yaml", "bench/local-test.sh"):
            with self.subTest(path=path):
                self.check_feedback((ROOT / path).read_text())


if __name__ == "__main__":
    unittest.main()
