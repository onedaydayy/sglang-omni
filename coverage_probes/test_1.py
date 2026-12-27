import pytest
runs = []
def test_repeated():
    runs.append(1)
    if len(runs) > 1:
        pytest.exit("repeat interrupted", returncode=0)
