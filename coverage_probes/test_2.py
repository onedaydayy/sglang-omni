import pytest
def test_parent(subtests):
    with subtests.test(msg="first"):
        assert True
    pytest.exit("parent interrupted", returncode=0)
