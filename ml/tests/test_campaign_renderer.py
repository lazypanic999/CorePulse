"""Offline Helm rendering protects the existing subscriber population fix."""

import subprocess
import sys
from pathlib import Path

import yaml

ROOT = Path(__file__).resolve().parents[2]


def test_renderer_preserves_other_resources_and_pins_the_supported_init_image():
    original = [
        {"kind": "Service", "metadata": {"name": "invented"}},
        {
            "kind": "Deployment",
            "metadata": {"name": "open5gs-populate"},
            "spec": {
                "template": {
                    "spec": {
                        "initContainers": [
                            {
                                "name": "init",
                                "image": "docker.io/gradiant/open5gs-dbctl:0.10.3",
                                "command": ["invented old command"],
                                "env": [{"name": "DB_URI", "value": "mongodb://invented"}],
                            }
                        ]
                    }
                }
            },
        },
    ]
    result = subprocess.run(
        [sys.executable, str(ROOT / "scripts/campaign-helm-renderer.py")],
        input=yaml.safe_dump_all(original),
        text=True,
        capture_output=True,
        check=True,
    )
    documents = list(yaml.safe_load_all(result.stdout))
    assert documents[0] == original[0]
    actual = documents[1]["spec"]["template"]["spec"]["initContainers"][0]
    assert actual["env"] == original[1]["spec"]["template"]["spec"]["initContainers"][0]["env"]
    assert actual["command"] == [
        "/bin/bash",
        "-c",
        (ROOT / "scripts/populate-subscriber.sh").read_text(),
    ]
    original[1]["spec"]["template"]["spec"]["initContainers"][0]["image"] = "unsupported"
    result = subprocess.run(
        [sys.executable, str(ROOT / "scripts/campaign-helm-renderer.py")],
        input=yaml.safe_dump_all(original),
        text=True,
        capture_output=True,
        check=False,
    )
    assert result.returncode != 0
    assert not result.stdout
