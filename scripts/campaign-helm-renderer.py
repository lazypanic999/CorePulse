#!/usr/bin/env python3
"""Preserve the lab's existing idempotent demo-subscriber fix during Helm upgrade."""
from pathlib import Path
import sys

import yaml

documents = list(yaml.safe_load_all(sys.stdin))
for document in documents:
    if document and document.get('kind') == 'Deployment' and document['metadata']['name'] == 'open5gs-populate':
        init = next(c for c in document['spec']['template']['spec']['initContainers'] if c['name'] == 'init')
        if init['image'] != 'docker.io/gradiant/open5gs-dbctl:0.10.3':
            raise SystemExit('Unsupported populate image')
        init['command'] = ['/bin/bash', '-c', Path(__file__).with_name('populate-subscriber.sh').read_text()]
yaml.safe_dump_all(documents, sys.stdout, sort_keys=False)
