import os
def test_retry(): assert int(os.environ["GITHUB_RUN_ATTEMPT"]) > 1
