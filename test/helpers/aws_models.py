import json, os, re, sqlite3, sys

SENS = re.compile(r'(credential|secret|password|sessiontoken|accesstoken|authtoken|authorizationtoken|idtoken|refreshtoken|privatekey|presign|signedurl|loginurl|portalurl|streamingurl|streamurl|embedurl|authorizedurl|signinurl|dashboardurl|sessionurl|connectionurl|accesskey|apikey|streamkey|^token$|^url$|downloadurl|logurl|presharedkey|stringseed|qrcode|headervalue)', re.I)
SKIP = re.compile(r'^(nexttoken|paginationtoken|continuationtoken|nextpagetoken|starttoken|clienttoken|idempotencytoken|marker|nextmarker)$', re.I)
BENIGN_SUFFIX = re.compile(r'(arn|id|type|status|config|configuration|enabled|policy|policies|expir|date|time|count|name|length|arns|ids|rotation|provider|format|required|version|source|settings|mode|kind|uri)$', re.I)
READ_OP = re.compile(r'^(get|describe|list)-')
FIRST_CAP = re.compile('(.)([A-Z][a-z]+)')
END_CAP = re.compile('([a-z0-9])([A-Z])')
SPECIAL_CASE = re.compile('[A-Z]{2,}s$')


def cli_name(operation):
    special = SPECIAL_CASE.search(operation)
    if special:
        operation = operation[: -len(special.group())] + '_' + special.group().lower()
    return END_CAP.sub(r'\1_\2', FIRST_CAP.sub(r'\1_\2', operation)).lower().replace('_', '-')


def output_hits(shapes, start):
    hits, seen = set(), set()

    def walk(shape_name, depth):
        if depth > 64 or shape_name in seen:
            return
        seen.add(shape_name)
        shape = shapes[shape_name]
        for member, value in shape.get('members', {}).items():
            if shapes[value['shape']].get('sensitive') or value.get('sensitive'):
                hits.add(f'{member}(sensitive)')
            elif SENS.search(member) and not SKIP.match(member) and not BENIGN_SUFFIX.search(member):
                hits.add(member)
            walk(value['shape'], depth + 1)
        for key in ('member', 'value'):
            if key in shape:
                if shapes[shape[key]['shape']].get('sensitive'):
                    hits.add(f'{key}(sensitive)')
                walk(shape[key]['shape'], depth + 1)

    walk(start, 0)
    return sorted(hits)


def streams_blob(shapes, output_shape):
    shape = shapes[output_shape]
    payload = shape.get('payload')
    if not payload:
        return False
    member = shapes[shape['members'][payload]['shape']]
    return member.get('type') == 'blob' or bool(member.get('streaming'))


def main():
    cli_root, wanted = sys.argv[1], sys.argv[2:]
    data = os.path.join(cli_root, 'botocore', 'data')
    index = sqlite3.connect('file:' + os.path.join(cli_root, 'data', 'ac.index') + '?mode=ro', uri=True)
    for service in wanted:
        directory = os.path.join(data, 's3' if service == 's3api' else service)
        versions = sorted(v for v in os.listdir(directory) if os.path.isdir(os.path.join(directory, v))) if os.path.isdir(directory) else []
        commands = [row[0] for row in index.execute('select command from command_table where parent = ?', ('aws.' + service,))]
        if not versions or not commands:
            print(json.dumps({'service': service, 'missing': True}))
            continue
        with open(os.path.join(directory, versions[-1], 'service-2.json')) as handle:
            model = json.load(handle)
        shapes = model['shapes']
        by_cli = {cli_name(name): definition for name, definition in model['operations'].items()}
        params = {}
        for command, name in index.execute('select command, argname from param_table where parent = ?', ('aws.' + service,)):
            params.setdefault(command, []).append(name)
        outfile = {row[0] for row in index.execute("select command from param_table where parent = ? and argname = 'outfile'", ('aws.' + service,))}
        for op in commands:
            definition = by_cli.get(op)
            output = definition.get('output', {}).get('shape') if definition else None
            print(json.dumps({
                'service': service,
                'op': op,
                'custom': definition is None,
                'streaming': bool(output) and streams_blob(shapes, output),
                'outfile': op in outfile,
                'params': sorted(params.get(op, [])),
                'sensitive': output_hits(shapes, output) if output and READ_OP.match(op) else [],
            }))


main()
