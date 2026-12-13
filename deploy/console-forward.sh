#!/bin/sh
# Expose a node's console, which binds loopback, on an address a browser can
# reach.
#
# Two cases:
#   - another machine: an SSH tunnel, restarted whenever it drops;
#   - this machine: socat, because a console binds loopback here too and SSH to
#     localhost is not always set up.
#
# One forward per node. Keep the port stable for the node you look at most and
# let the others pick a free one; the console URL is stored per node, so a port
# only has to be correct where it is written down.
#
# Usage:
#   console-forward.sh ssh  <bind> <local-port> <ssh-target> <remote-host> <remote-port>
#   console-forward.sh socat <bind> <local-port> <remote-host> <remote-port>
set -eu

mode=${1:?mode: ssh or socat}
bind=${2:?bind address}
lport=${3:?local port}

if [ "$mode" = "socat" ]; then
    rport=${4:?remote port}
    rhost=${5:-127.0.0.1}
    while true; do
        socat "TCP-LISTEN:${lport},bind=${bind},fork,reuseaddr" "TCP:${rhost}:${rport}"
        sleep 1
    done
fi

target=${4:?ssh target}
rhost=${5:-127.0.0.1}
rport=${6:?remote port}
while true; do
    ssh -N -F "${SSH_CONFIG:-$HOME/.ssh/config}" \
        -o BatchMode=yes -o ExitOnForwardFailure=yes -o ServerAliveInterval=15 \
        -L "${bind}:${lport}:${rhost}:${rport}" "$target"
    sleep 3
done
