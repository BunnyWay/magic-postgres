# The official image plus the backup tool. It tests the test tools, and it is
# not the product.
FROM postgres:19-trixie
RUN apt-get update \
 && apt-get install -y --no-install-recommends pgbackrest \
 && rm -rf /var/lib/apt/lists/*
