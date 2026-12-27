import json
from pathlib import Path
def pytest_collection_finish(session):
    for item in session.items[:]:
        if item.name == "test_repeated":
            session.items.append(item)
        if item.name == "test_missing" and not session.config.option.collectonly:
            session.items.remove(item)

def pytest_unconfigure(config):
    directory = config.getoption("--partition-coverage-dir")
    if config.getoption("--auto-partition-id", default=None) == 3:
        for path in Path(directory).glob("attempt-*.json"):
            report = json.loads(path.read_text())
            report["finished"] = "false"
            path.write_text(json.dumps(report))
