trap 'kill "${PANE_PID:-0}"; killgrp "${BROKER_PID:-}"' EXIT
