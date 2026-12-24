import re
import sys

VALUE = r'(?:"(?:[^"\\]|\\.)*"|\'[^\']*\'|[^\s"\']+)+'
ASSIGN = re.compile(r'^\s*[A-Za-z_]\w*=' + r'(?:"(?:[^"\\]|\\.)*"|\'[^\']*\'|[^\s"\']*)*' + r'\s+')
BROKER_CMD = r'"\$\{BROKER_CMD\[@\]\}"'
DAEMON = r'"?(?:[^\s"]*/)?the-broker"?(?=\s|$)'
GO_RUN = r'go\s+run\s+(?:-\S+\s+)*\S*cmd/the-broker\b'
RUNNER = r'(?:' + BROKER_CMD + r'|' + DAEMON + r'|' + GO_RUN + r')'
PREFIX = r'(?:(?:setsid|nohup|exec|env|timeout|-\S+|\d+[smh]?|[A-Za-z_]\w*=' + VALUE + r')\s+)*'
SETSID_START = re.compile(r'^setsid\s+' + RUNNER)
TIMEOUT_START = re.compile(r'^timeout\s+--kill-after=\d+\s+\d+\s+(?:env\s+(?:[A-Za-z_]\w*=' + VALUE + r'\s+)*)?' + RUNNER)
IS_START = re.compile(BROKER_CMD + r'|\b' + GO_RUN + r'|^' + PREFIX + DAEMON)
PID_ASSIGN = re.compile(r'^([A-Za-z_]\w*)=\$!\s*$')
HEREDOC = re.compile(r'<<-?\s*[\'"]?(\w+)[\'"]?')


def strip_comment(line):
    quote = None
    for i, c in enumerate(line):
        if quote:
            if c == quote:
                quote = None
        elif c in '"\'':
            quote = c
        elif c == '#' and (i == 0 or line[i - 1] in ' \t;'):
            return line[:i]
    return line


def statements(path):
    out = []
    pending = None
    heredoc_end = None
    for number, raw in enumerate(open(path), 1):
        raw = raw.rstrip('\n')
        if heredoc_end is not None:
            if raw.strip() == heredoc_end:
                heredoc_end = None
            continue
        line = strip_comment(raw)
        if pending is None:
            pending = (number, '')
        text = pending[1] + line
        if text.endswith('\\'):
            pending = (pending[0], text[:-1] + ' ')
            continue
        marker = HEREDOC.search(text)
        out.append((pending[0], text))
        pending = None
        if marker:
            heredoc_end = marker.group(1)
    return out


def segments(text):
    parts = []
    current = ''
    quote = None
    i = 0
    while i < len(text):
        c = text[i]
        if quote:
            current += c
            if c == quote:
                quote = None
        elif c in '"\'':
            quote = c
            current += c
        elif text[i:i + 2] in ('&&', '||'):
            parts.append((current, False))
            current = ''
            i += 1
        elif c in ';|':
            parts.append((current, False))
            current = ''
        elif c == '&' and (i == 0 or text[i - 1] != '>') and text[i + 1:i + 2] != '>':
            parts.append((current, True))
            current = ''
        else:
            current += c
        i += 1
    parts.append((current, False))
    return [(p.strip(), bg) for p, bg in parts if p.strip()]


def command_of(segment):
    while True:
        m = ASSIGN.match(segment + ' ')
        if not m:
            return segment.strip()
        segment = (segment + ' ')[m.end():]


def check(path):
    problems = []
    flat = []
    for number, text in statements(path):
        for segment, bg in segments(text):
            flat.append((number, segment, bg))
            if segment.startswith('trap '):
                body = re.search(r"trap\s+'([^']*)'", segment)
                if body:
                    for inner, inner_bg in segments(body.group(1)):
                        flat.append((number, inner, inner_bg))
    broker_vars = set()
    for index, (number, segment, bg) in enumerate(flat):
        command = command_of(segment)
        if IS_START.search(command) and not command.startswith(('echo ', 'cat ', 'grep ', 'cd ')):
            allowed = SETSID_START.match(command) or (not bg and TIMEOUT_START.match(command))
            if not allowed:
                problems.append((number, 'broker start is not `setsid <runner>` (or foreground `timeout --kill-after=N T [env ...] <runner>`)'))
            follower = flat[index + 1] if index + 1 < len(flat) else None
            if bg and follower:
                pid = PID_ASSIGN.match(follower[1])
                if pid:
                    broker_vars.add(pid.group(1))
    for number, segment, bg in flat:
        command = command_of(segment)
        if not re.match(r'kill(\s|$)', command):
            continue
        args = command[4:]
        if ':-0}' in args:
            problems.append((number, 'kill with a `:-0}` default becomes `kill 0` and signals the whole script group; use killgrp'))
        if re.search(r'(^|\s)-0(\s|$)', args):
            continue
        for var in broker_vars:
            if re.search(r'\$\{?' + var + r'\b', args):
                problems.append((number, 'kill of broker PID $%s; use killgrp' % var))
    return problems


if __name__ == '__main__':
    failed = 0
    for path in sys.argv[1:]:
        for number, reason in check(path):
            print('%s:%d: %s' % (path, number, reason))
            failed = 1
    sys.exit(failed)
