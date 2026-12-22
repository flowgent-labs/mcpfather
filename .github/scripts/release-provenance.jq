.repo == $repo and .pr == $pr and .head == $head and .image == $image and
(.tree | test("^([0-9a-f]{40}|[0-9a-f]{64})$")) and
(.dirty_tag == ("dirty-pr" + ($pr|tostring) + "-" + $head[0:8] + "-" + $run)) and
(.generator_digest | test("^sha256:[0-9a-f]{64}$")) and
(.server_digest | test("^sha256:[0-9a-f]{64}$")) and
(.chart_version | test("^[0-9]+\\.[0-9]+\\.[0-9]+-dirty\\.[a-z0-9.]+$")) and
(.chart_sha256 | test("^[0-9a-f]{64}$"))
