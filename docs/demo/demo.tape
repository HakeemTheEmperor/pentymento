# SPDX-License-Identifier: Apache-2.0
# Copyright 2026 Toluwalase Akinyemi

# The two-act demo (PRD 11.2, Brand 9.3), recorded with VHS
# (https://github.com/charmbracelet/vhs) after docs/demo/setup.sh, as root:
#
#   vhs docs/demo/demo.tape
#
# Real commands and real timings; the hidden steps only set the prompt and
# shortcuts, and hand the repository to the service user. TestDemo
# (cmd/pentym/demo_integration_test.go) runs the same steps in CI.

Output docs/demo/demo.gif

Set Shell bash
Set FontFamily "JetBrains Mono"
Set FontSize 16
Set Width 1040
Set Height 640
Set Padding 20
Set TypingSpeed 35ms
Set Theme { "name": "Pentymento Dark", "background": "#16151B", "foreground": "#ECEBF2", "cursor": "#A5B4FC", "selection": "#3730A3", "black": "#2A2933", "red": "#F87171", "green": "#4ADE80", "yellow": "#FBBF24", "blue": "#A5B4FC", "magenta": "#C4B5FD", "cyan": "#7DD3FC", "white": "#ECEBF2", "brightBlack": "#A09FAB", "brightRed": "#FCA5A5", "brightGreen": "#86EFAC", "brightYellow": "#FDE68A", "brightBlue": "#C7D2FE", "brightMagenta": "#DDD6FE", "brightCyan": "#BAE6FD", "brightWhite": "#FFFFFF" }

Hide
Type `export PS1='\[\e[38;2;165;180;252m\]$ \[\e[0m\]'` Enter
Type `psql() { docker exec -i pentym-demo-pg psql -X -q -U postgres -d app "$@"; }` Enter
Type `mongosh() { docker exec -i pentym-demo-mg mongosh --quiet "$@"; }` Enter
Type "clear" Enter
Show

# Set up: an encrypted repository, a first snapshot, the agent as a service.
Type "pentym init --key file:/etc/pentym/secrets/key1 --key file:/etc/pentym/secrets/key2 --agent-key file:/etc/pentym/secrets/agent-key" Enter
Sleep 4s
Type "pentym backup demo-pg && pentym backup demo-mg" Enter
Sleep 15s
Hide
Type "chown -R pentym:pentym /var/lib/pentym/demo-repo && clear" Enter
Show
Type "pentym agent install && pentym agent start" Enter
Sleep 4s

# Both databases under load.
Type "docker exec -d pentym-demo-pg pgbench -n -c 2 -R 20 -T 3600 -U postgres app" Enter
Type `mongosh --eval 'while (true) { db.getSiblingDB("shop").events.insertOne({at: new Date()}); sleep(50) }' &` Enter
Sleep 20s
Type "clear" Enter

# Act 1.
Type `psql -c "DROP TABLE pgbench_accounts"` Enter
Sleep 1s
Type `psql -c "INSERT INTO pgbench_history (tid, bid, aid, delta, mtime, filler) VALUES (1, 1, 1, 0, now(), 'after the drop')"` Enter
Type "until grep -q 'demo-pg --before-event' /tmp/pentym-demo-slack.txt 2>/dev/null; do sleep 1; done; cat /tmp/pentym-demo-slack.txt" Enter
Sleep 4s
Type "pentym restore demo-pg --before-event 1" Enter
Sleep 2s
Hide
Type "demo passphrase one" Enter
Show
Sleep 60s
Type `psql -c "\dt pgbench_accounts*" -c "SELECT filler FROM pgbench_history WHERE filler = 'after the drop'"` Enter
Sleep 5s
Type "clear" Enter

# Act 2: the same flow, the same commands.
Type `mongosh --eval 'db.getSiblingDB("shop").orders.drop()'` Enter
Sleep 1s
Type `mongosh --eval 'db.getSiblingDB("shop").audit.insertOne({what: "after the drop"})'` Enter
Type "until grep -q 'demo-mg --before-event' /tmp/pentym-demo-slack.txt 2>/dev/null; do sleep 1; done; tail -n 12 /tmp/pentym-demo-slack.txt" Enter
Sleep 4s
Type "pentym restore demo-mg --before-event 1" Enter
Sleep 2s
Hide
Type "demo passphrase one" Enter
Show
Sleep 45s
Type `mongosh --eval 'db.getSiblingDB("shop").getCollectionNames()'` Enter
Sleep 4s
Type "clear" Enter

# The recovery windows, a verification, and the numbers.
Type "pentym status" Enter
Sleep 5s
Type "pentym verify demo-pg --level standard" Enter
Sleep 2s
Hide
Type "demo passphrase one" Enter
Show
Sleep 60s
Type "awk '/bench:begin/{f=1;next} /bench:end/{f=0} f' README.md | cut -c1-100" Enter
Sleep 8s
