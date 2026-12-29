#!/bin/sh
# Runs the bot on a throwaway repository. Models are real, everything outgoing
# is a dry run.
#
#   ./demo.sh clean    the whole story: review, your menu, one fix, and then a
#                      second look by a bot that remembers nothing
#   ./demo.sh fix      fix, answer or decline what people wrote in a review
#   ./demo.sh build    turn a Jira ticket into a pull request
#   ./demo.sh slack-review | slack-build
#
# A second argument picks the engine (claude or buckley), a third the command
# that runs recipes ("eusocia" or "buckley eusocia").
set -eu
here=$(cd "$(dirname "$0")" && pwd)
root=$(cd "$here/../.." && pwd)
usage="usage: demo.sh clean|fix|build|slack-review|slack-build [claude|buckley] [runner]"
story=${1:?$usage}
engine=${2:-claude}
runner=${3:-$root/dist/eusocia}

tmp=$(mktemp -d "${TMPDIR:-/tmp}/pr-bot.XXXXXX")
if [ -x "$root/dist/prbot" ]; then
  cp "$root/dist/prbot" "$tmp/prbot"
else
  (cd "$root" && kuda build --no-cache -o "$tmp/prbot" ./cmd/prbot)
fi

# The same team, with the engine as a one-line override.
mkdir "$tmp/team"
printf 'name = "payments-demo"\nextends = "%s"\n[engine]\nuse = "%s"\n' "$here/teams/payments" "$engine" > "$tmp/team/team.toml"

cp -R "$here/testdata/repo" "$tmp/repo"
cd "$tmp/repo"
git init --quiet -b main
git config user.name paybot
git config user.email paybot@example.com
git config commit.gpgsign false
git add -A && git commit --quiet -m "Keep payments and split bills"
git switch --quiet -c refund
if [ -d "$here/testdata/change" ]; then
  cp "$here"/testdata/change/* .
else
  printf '// sample refund change for pure-Kuda pr-bot demo\npkg main\n' > refund.kd
fi
git add -A && git commit --quiet -m "Add a refund endpoint"
git switch --quiet main
cd "$tmp"

# bot NAME EVENT FIXTURES: one run, then what it would have posted.
bot() {
  $runner run --no-cache --format json \
    --param bin="$tmp/prbot" --param team="$tmp/team" --param repo="$tmp/repo" --param work="$tmp/$1" \
    --param event="$2" --param fixtures="$3" "$here/pr-bot.eus" > "$tmp/$1.json" 2> "$tmp/$1.log" ||
    { echo "the $1 run failed; see $tmp/$1.log" >&2; exit 1; }
  echo
  echo "----- $1"
  sed '/pr-bot:ledger/d' "$tmp/$1/outbox.md"
}

events=$here/testdata/events
case $story in
  clean)
    bot review "$events/github-review-comment.json" "$here/testdata/fixtures"
    echo "----- your decision"
    if [ -t 0 ]; then
      ./prbot menu --work review
    else
      ./prbot menu --work review --say fix
    fi
    [ -e decision.json ] || exit 0
    # The next run finds the bot's comment on the PR, as it would on GitHub.
    mkdir seen && cp "$here/testdata/fixtures/pr.json" review/sticky.md seen/
    bot fix "$tmp/decision.json" "$tmp/seen"
    # No memory this time: does a fresh review still find something?
    bot second-look "$events/github-review-comment.json" "$here/testdata/fixtures"
    ;;
  fix) bot fix "$events/github-fix-comment.json" "$here/testdata/reviewed" ;;
  build) bot build "$events/jira-label.json" "$here/testdata/fixtures" ;;
  slack-review | slack-build) bot "$story" "$events/$story.json" "$here/testdata/fixtures" ;;
  *) echo "$usage" >&2; exit 2 ;;
esac
echo
echo "Everything is in $tmp"
