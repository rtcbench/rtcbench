import pathlib
import unittest


ROOT = pathlib.Path(__file__).resolve().parents[1]


class LiveKitFeedbackConfigTests(unittest.TestCase):
    def check_feedback(self, text):
        self.assertIn("  congestion_control:\n    use_send_side_bwe: true\n", text)
        self.assertNotIn("min_channel_capacity", text)

    def test_docker_and_local_configs_use_same_feedback_policy(self):
        for path in ("docker/livekit/livekit.yaml", "scripts/bench/local-test.sh"):
            with self.subTest(path=path):
                self.check_feedback((ROOT / path).read_text())


if __name__ == "__main__":
    unittest.main()
