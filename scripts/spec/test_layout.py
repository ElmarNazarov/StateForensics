"""Unit tests for layout.py: a synthetic tree that matches, then one drift at a time."""

from __future__ import annotations

import pathlib
import shutil
import sys
import tempfile
import unittest

sys.path.insert(0, str(pathlib.Path(__file__).resolve().parent))

import layout
import manifest

SPEC = "# Spec\n\n```text\n  adapters/{csv,kafka}\n  labs/{state-model}\n```\n"
CONNECTOR = """package sources

var SupportedAdapters = map[string][]string{
\t"csv-v1":   {"batch"},
\t"kafka-v1": {"stream"},
}

func Open(spec domain.SourceSpec, env Env) (Connector, error) {
\tswitch spec.Adapter {
\tcase "csv-v1":
\t\treturn nil, nil
\tcase "kafka-v1":
\t\treturn nil, nil
\t}
\treturn nil, nil
}
"""
PROFILES = """package lab

const (
\tProfile = "demo@1"
)

func Demo() *sdk.Profile {
\tp := &sdk.Profile{Name: Profile, FixtureVersion: "demo@1+fixture.1"}
\tp.Adapters = []sdk.Adapter{
\t\tfn{sdk.Spec{ID: "demo.replay@1", Kind: "replay_event"}, nil},
\t}
\tp.Faults = []sdk.FaultSpec{
\t\t{ID: "drop_event", Description: "dropped"},
\t}
\treturn p
}

func Fixtures() map[string]func() *sdk.Profile {
\treturn map[string]func() *sdk.Profile{Profile: Demo}
}
"""
PLUGIN = 'package plugins\n\nconst LabProfileName = "plugin-lab@1"\n'


def adapter_readme(ids: str, status: str = "supported", extra: str = "") -> str:
    return (
        f"# A\n\n- **Adapter ids:** {ids}\n- **Status:** {status}\n\n- `internal/sources/connector.go::Open`\n{extra}"
    )


class LayoutTest(unittest.TestCase):
    def setUp(self) -> None:
        self.root = pathlib.Path(tempfile.mkdtemp())
        self.sections = manifest.section10(SPEC)
        files = {
            "internal/sources/connector.go": CONNECTOR,
            "internal/lab/profiles.go": PROFILES,
            "internal/plugins/labprofile.go": PLUGIN,
            "adapters/README.md": "[csv](csv/README.md) [kafka](kafka/README.md)",
            "adapters/csv/README.md": adapter_readme("`csv-v1`"),
            "adapters/kafka/README.md": adapter_readme("`kafka-v1`", "partial"),
            "labs/README.md": "[state-model](state-model/README.md) [demo](demo/README.md) [plugin](plugin/README.md)",
            "labs/state-model/README.md": "# Model\n",
            "labs/demo/README.md": "- **Profile:** `demo@1`\n- **Fixture version:** `demo@1+fixture.1`\n\n`demo.replay@1` `drop_event`\n",
            "labs/plugin/README.md": "- **Profile:** `plugin-lab@1`\n",
        }
        for rel, text in files.items():
            p = self.root / rel
            p.parent.mkdir(parents=True, exist_ok=True)
            p.write_text(text, encoding="utf-8")

    def tearDown(self) -> None:
        shutil.rmtree(self.root)

    def write(self, rel: str, text: str) -> None:
        (self.root / rel).write_text(text, encoding="utf-8")

    def errors(self) -> list[str]:
        return layout.check(self.root, self.sections)

    def assertError(self, fragment: str) -> None:
        errs = self.errors()
        self.assertTrue(any(fragment in e for e in errs), f"no error containing {fragment!r} in {errs}")

    def test_matching_tree_passes(self) -> None:
        self.assertEqual(self.errors(), [])

    def test_registered_adapter_not_documented(self) -> None:
        self.write(
            "internal/sources/connector.go",
            CONNECTOR.replace(
                '\t"kafka-v1": {"stream"},\n', '\t"kafka-v1": {"stream"},\n\t"amqp-v1": {"stream"},\n'
            ).replace('case "kafka-v1":', 'case "kafka-v1", "amqp-v1":'),
        )
        self.assertError("amqp-v1: registered in SupportedAdapters but not documented")

    def test_documented_adapter_not_registered(self) -> None:
        self.write("adapters/kafka/README.md", adapter_readme("`kafka-v1`, `kafka-v2`"))
        self.assertError("kafka-v2 is not registered")

    def test_registered_but_not_wired(self) -> None:
        self.write("internal/sources/connector.go", CONNECTOR.replace('\tcase "kafka-v1":\n\t\treturn nil, nil\n', ""))
        self.assertError("kafka-v1: registered in SupportedAdapters but not wired in Open")

    def test_spec_directory_missing(self) -> None:
        shutil.rmtree(self.root / "adapters/kafka")
        self.write("adapters/csv/README.md", adapter_readme("`csv-v1`, `kafka-v1`"))
        self.assertError("adapters/kafka: listed in specification section 10 but missing")

    def test_bad_status_and_duplicate_id(self) -> None:
        self.write("adapters/kafka/README.md", adapter_readme("`csv-v1`, `kafka-v1`", "done"))
        self.assertError("**Status:** must start with")
        self.assertError("csv-v1 also documented")

    def test_missing_path_and_test_name(self) -> None:
        self.write(
            "adapters/csv/README.md",
            adapter_readme(
                "`csv-v1`", extra="- `internal/sources/nope.go`\n- `internal/sources/connector.go::TestMissing`\n"
            ),
        )
        self.assertError("path internal/sources/nope.go does not exist")
        self.assertError("does not define TestMissing")

    def test_index_must_link_every_directory(self) -> None:
        self.write("adapters/README.md", "[csv](csv/README.md)")
        self.assertError("adapters/README.md does not link kafka/")

    def test_lab_profile_not_documented(self) -> None:
        (self.root / "labs/demo/README.md").write_text("# no profile line\n", encoding="utf-8")
        self.assertError("lab profile demo@1: registered in code but not documented")

    def test_lab_adapter_fault_and_version_drift(self) -> None:
        self.write("labs/demo/README.md", "- **Profile:** `demo@1`\n- **Fixture version:** `demo@1+fixture.0`\n")
        self.assertError("fixture version must be demo@1+fixture.1")
        self.assertError("action adapter demo.replay@1 of demo@1 is not documented")
        self.assertError("fault drop_event of demo@1 is not documented")

    def test_unknown_lab_profile(self) -> None:
        self.write("labs/plugin/README.md", "- **Profile:** `plugin-lab@1`, `ghost@1`\n")
        self.assertError("profile ghost@1 is not registered in code")


if __name__ == "__main__":
    unittest.main(verbosity=1)
