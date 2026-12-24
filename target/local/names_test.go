package local_test

import (
	"slices"
	"strings"
	"testing"

	eusocia "github.com/odvcencio/eusocia"
	"github.com/odvcencio/eusocia/compile"
	"github.com/odvcencio/eusocia/dialect/core"
	"github.com/odvcencio/eusocia/target/local"
)

// A name means the nearest step that carries it, the same one the step waits
// for: its own item's, its own template's, and only then one further out.
func TestNamesMeanTheNearestStep(t *testing.T) {
	const two = `exec "two" { after one argv = ["sh", "-c", "echo $0:$1:$2 >> done.log", x, one.stdout, "${one.stdout}"] }`
	for _, tc := range []struct{ name, src, want string }{
		{"items of a list", `pipeline "p" { for_each x in ["a", "b", "c"] { exec "one" { argv = ["echo", x] } ` + two + ` } }`,
			"a:a:a b:b:b c:c:c"},
		{"items of a list with a limit", `pipeline "p" { for_each x in ["a", "b", "c"] { concurrency = 2 exec "one" { argv = ["echo", x] } ` + two + ` } }`,
			"a:a:a b:b:b c:c:c"},
		{"a block inside an item", `pipeline "p" { for_each x in ["a", "b"] { exec "one" { argv = ["echo", x] } parallel "q" { ` + two + ` } } }`,
			"a:a:a b:b:b"},
		{"a list in a list", `pipeline "p" { for_each y in ["1", "2"] { for_each x in ["a", "b"] { exec "one" { argv = ["sh", "-c", "echo $0$1", y, x] } ` + two + ` } } }`,
			"a:1a:1a a:2a:2a b:1b:1b b:2b:2b"},
		{"a template used twice", `template check(x: string) { exec "one" { argv = ["echo", x] } ` + two + ` }
			pipeline "p" { check "first" { x = "a" } check "second" { x = "b" } }`,
			"a:a:a b:b:b"},
		{"a condition", `pipeline "p" { for_each x in ["a", "b"] { exec "one" { argv = ["echo", x] }
			exec "two" { after one when = one.stdout == "b" argv = ["sh", "-c", "echo $0 >> done.log", x] } } }`,
			"b"},
		{"a skipped step has no result", `pipeline "p" { for_each x in ["a", "b"] { exec "one" { when = x == "a" argv = ["echo", x] }
			exec "two" { argv = ["sh", "-c", "echo $0:$1 >> done.log", x, one.stdout] } } }`,
			"a:a b:"},
		{"after the list, its last item", `pipeline "p" { for_each x in ["a", "b", "c"] { exec "one" { argv = ["echo", x] } }
			exec "two" { after one argv = ["sh", "-c", "echo $0:$1 >> done.log", one.stdout, "${one.stdout}"] } }`,
			"c:c"},
		{"an equal name outside the list", `pipeline "p" { exec "one" { argv = ["echo", "out"] }
			for_each x in ["a", "b"] { exec "two" { after one argv = ["sh", "-c", "echo $0:$1 >> done.log", x, one.stdout] } } }`,
			"a:out b:out"},
		{"inside a loop and before it", `pipeline "p" { exec "one" { argv = ["echo", "out"] }
			loop "l"(max = 3) { after one exec "one" { argv = ["sh", "-c", "echo in | tee -a done.log"] } } until one.stdout == "in" }`,
			"in"},
		{"the condition of a block", `pipeline "p" { exec "one" { argv = ["echo", "out"] }
			parallel "q" { after one when = one.stdout == "out" exec "one" { argv = ["sh", "-c", "echo in >> done.log"] } } }`,
			"in"},
		{"a block written before the step it waits for", `pipeline "p" { for_each x in ["a", "b"] { parallel "q" { ` + two + ` } exec "one" { argv = ["echo", x] } } }`,
			"a:a:a b:b:b"},
		{"a step in a block, with an equal name further out", `pipeline "p" {
			stage "s" { stage "b" { exec "one" { argv = ["echo", "in"] } } exec "two" { after one argv = ["sh", "-c", "echo $0 >> done.log", one.stdout] } }
			exec "one" { argv = ["echo", "out"] } }`,
			"in"},
		{"a step in a block of the same item", `pipeline "p" { for_each x in ["a", "b"] { stage "s" { exec "one" { argv = ["echo", x] } } ` + two + ` } }`,
			"a:a:a b:b:b"},
		{"after the list, a block of its last item", `pipeline "p" { for_each x in ["a", "b"] { stage "s" { exec "one" { argv = ["echo", x] } } }
			exec "two" { after one argv = ["sh", "-c", "echo $0 >> done.log", one.stdout] } }`,
			"b"},
		{"after the list, a step without a label", `pipeline "p" { for_each x in ["a", "b"] { exec { argv = ["echo", x] } }
			stage "s" { exec "two" { argv = ["sh", "-c", "echo $0 >> done.log", exec.stdout] } } }`,
			"b"},
		{"a step with the name of its block", `pipeline "p" { stage "one" { exec "one" { argv = ["echo", "in"] } }
			exec "two" { after one argv = ["sh", "-c", "echo $0 >> done.log", one.stdout] } }`,
			"in"},
		{"alternatives of which one runs", `pipeline "p" { stage "a" { exec "one" { when = false argv = ["echo", "a"] } } stage "b" { exec "one" { argv = ["echo", "b"] } }
			exec "two" { after b argv = ["sh", "-c", "echo $0 >> done.log", one.stdout] } }`,
			"b"},
		{"a step outside the block", `pipeline "p" { parallel "q" { exec "one" { argv = ["sh", "-c", "sleep 0.2; echo x"] }
			stage "s" { exec "two" { after one argv = ["sh", "-c", "echo $0 >> done.log", one.stdout] } } } }`,
			"x"},
		{"a value in a string", `pipeline "p" { parallel "q" { exec "one" { argv = ["sh", "-c", "sleep 0.2; echo x"] }
			exec "two" { argv = ["sh", "-c", "echo $0 >> done.log", "<${one.stdout}>"] } } }`,
			"<x>"},
		{"a value from the round before", `pipeline "p" { loop "l"(max = 3) {
			stage "f" { exec "two" { argv = ["sh", "-c", "echo saw:$0 >> done.log", one.stdout] } }
			stage "r" { exec "one" { argv = ["sh", "-c", "echo r >> n; echo $(wc -l < n)"] } } } until false }`,
			"saw: saw:1 saw:2"},
		{"a string with the round before", `pipeline "p" { loop "l"(max = 2) {
			exec "two" { argv = ["sh", "-c", "echo $0 >> done.log", "${one.exit_code}"] } exec "one" { after two argv = ["true"] } } until false }`,
			"${one.exit_code} 0"},
		{"fields of records in a list", `pipeline "p" { for_each t in [{ id = "a", n = 1 }, { id = "b", n = 2 }] {
			exec "two" { argv = ["sh", "-c", "echo $0:$1 >> done.log", t.id, "${t.n}"] } } }`,
			"a:1 b:2"},
		{"after a template", `template t(x: string) { exec "one" { argv = ["sh", "-c", "sleep 0.2; echo $0 >> done.log", x] } exec "other" { argv = ["true"] } }
			pipeline "p" { concurrency = 9 t "first" { x = "1" } exec "two" { after first argv = ["sh", "-c", "echo $(wc -l < done.log)done >> done.log"] } }`,
			"1 1done"},
		{"a template after a step", `template t(x: string) { exec "one" { argv = ["sh", "-c", "echo $(wc -l < done.log)$0 >> done.log", x] } }
			pipeline "p" { exec "two" { argv = ["sh", "-c", "sleep 0.2; echo two >> done.log"] } t "first" { after two x = "one" } }`,
			"1one two"},
		{"a label with a space", `pipeline "p" { parallel "q" { exec "unit test" { argv = ["sh", "-c", "sleep 0.2; echo x"] }
			exec "two" { after unit_test argv = ["sh", "-c", "echo $0:$1 >> done.log", unit_test.stdout, "${unit_test.stdout}"] } } }`,
			"x:x"},
		{"after a list by its name", `pipeline "p" { for_each x in ["1", "2"] { exec "one" { argv = ["sh", "-c", "sleep 0.$0; echo $0 >> done.log", x] } }
			exec "two" { after x argv = ["sh", "-c", "echo $(wc -l < done.log)done >> done.log"] } }`,
			"1 2 2done"},
		{"equal names in two stages", `pipeline "p" { stage "z" { exec "one" { argv = ["echo", "z"] } } stage "a" { exec "one" { argv = ["echo", "a"] } }
			stage "c" { exec "two" { after one argv = ["sh", "-c", "echo $0 >> done.log", one.stdout] } } }`,
			"z"},
		{"an equal name in a later list", `pipeline "p" { stage "a" { exec "one" { argv = ["echo", "first"] } } stage "b" { exec "two" { after one argv = ["sh", "-c", "echo $0 >> done.log", one.stdout] } }
			for_each x in ["1", "2"] { exec "one" { argv = ["echo", x] } } }`,
			"first"},
		{"an equal name in a stage of a later list", `pipeline "p" { stage "a" { exec "one" { argv = ["echo", "first"] } } stage "b" { exec "two" { after one argv = ["sh", "-c", "echo $0 >> done.log", one.stdout] } }
			for_each x in ["1", "2"] { stage "s" { exec "one" { argv = ["echo", x] } } } }`,
			"first"},
		{"an equal name in a later template", `template t() { exec "one" { argv = ["echo", "later"] } }
			pipeline "p" { stage "a" { exec "one" { argv = ["echo", "first"] } } stage "b" { exec "two" { argv = ["sh", "-c", "echo $0 >> done.log", one.stdout] } } t "u" {} }`,
			"first"},
		{"two lists", `pipeline "p" { for_each x in ["1", "2"] { exec "one" { argv = ["echo", "a", x] } } for_each y in ["1", "2"] { exec "one" { argv = ["echo", "b", y] } }
			exec "two" { after one argv = ["sh", "-c", "echo $0 | tr ' ' - >> done.log", one.stdout] } }`,
			"a-2"},
		{"two lists with a limit", `pipeline "p" { for_each x in ["1", "2"] { concurrency = 2 exec "one" { argv = ["echo", "a", x] } } for_each y in ["1", "2"] { concurrency = 2 exec "one" { argv = ["echo", "b", y] } }
			exec "two" { after one argv = ["sh", "-c", "echo $0 | tr ' ' - >> done.log", one.stdout] } }`,
			"a-2"},
		{"a string that names a later stage", `pipeline "p" { exec "one" { argv = ["sh", "-c", "echo hi", "${late.stdout}"] }
			stage "a" { exec "two" { after one argv = ["sh", "-c", "echo $0 >> done.log", one.stdout] } } stage "b" { exec "late" { argv = ["true"] } } }`,
			"hi"},
		{"a string that names a step that waits", `pipeline "p" { exec "plan" { argv = ["sh", "-c", "echo 1-plan >> done.log", "see ${apply.stdout}"] }
			stage "s" { exec "apply" { after plan argv = ["sh", "-c", "echo $(wc -l < done.log)-apply >> done.log"] } } }`,
			"1-apply 1-plan"},
		{"stages that read each other in a loop", `pipeline "p" { loop "l"(max = 2) {
			stage "a" { exec "draft" { argv = ["sh", "-c", "echo draft:$0 >> done.log; echo D", review.stdout] } }
			stage "b" { exec "review" { argv = ["sh", "-c", "echo review:$0 >> done.log; echo R", draft.stdout] } } } until false }`,
			"draft: draft:R review:D review:D"},
		{"either of two stages in a parallel", `pipeline "p" { parallel "q" { stage "prod" { when = false exec "url" { argv = ["echo", "prod"] } }
			stage "dev" { exec "url" { argv = ["sh", "-c", "sleep 0.3; echo dev"] } }
			exec "two" { argv = ["sh", "-c", "echo $0 >> done.log", url.stdout] } } }`,
			"dev"},
		{"either of two stages in a row", `pipeline "p" { stage "prod" { when = false exec "url" { argv = ["echo", "prod"] } } stage "dev" { exec "url" { argv = ["echo", "dev"] } }
			exec "two" { argv = ["sh", "-c", "echo $0 >> done.log", url.stdout] } }`,
			"dev"},
		{"either of two stages, in a string", `pipeline "p" { stage "prod" { when = false exec "url" { argv = ["echo", "prod"] } } stage "dev" { exec "url" { argv = ["echo", "dev"] } }
			exec "two" { argv = ["sh", "-c", "echo $0 >> done.log", "${url.stdout}"] } }`,
			"dev"},
		{"a string after a whole list", `pipeline "p" { for_each x in ["1", "2", "3"] { exec "one" { argv = ["echo", x] } }
			exec "two" { after x argv = ["sh", "-c", "echo $0 >> done.log", "${one.stdout}"] } }`,
			"3"},
		{"the second of three alternatives", `pipeline "p" { stage "a" { when = false exec "one" { argv = ["echo", "a"] } } stage "b" { exec "one" { argv = ["echo", "b"] } }
			for_each x in ["1", "2"] { exec "one" { argv = ["echo", x] } }
			exec "two" { argv = ["sh", "-c", "echo $0:$1 >> done.log", one.stdout, "${one.stdout}"] } }`,
			"b:b"},
		{"a value that cannot be there", `pipeline "p" { exec "one" { argv = ["echo", "x", d.stdout] }
			for_each x in ["1"] { stage "s" { exec "one" { argv = ["echo", "other"] } } }
			stage "z" { exec "d" { argv = ["sh", "-c", "echo $0: >> done.log", one.stdout] } } }`,
			":"},
		{"an alternative to a step that runs later", `pipeline "p" { exec "one" { after d argv = ["echo", "late"] } stage "s" { exec "one" { argv = ["echo", "other"] } }
			exec "two" { argv = ["sh", "-c", "echo $0: >> done.log", "${one.nothing}"] } exec "d" { after two argv = ["true"] } }`,
			"${one.nothing}:"},
		{"the round before, not another step", `pipeline "p" { stage "z" { exec "one" { argv = ["echo", "far"] } } loop "l"(max = 2) {
			stage "a" { exec "two" { argv = ["sh", "-c", "echo $0: >> done.log", one.stdout] } }
			stage "b" { exec "one" { argv = ["echo", "b"] } } for_each x in ["1"] { exec "one" { argv = ["echo", "item"] } } } until false }`,
			": b:"},
		{"the end of a loop", `pipeline "p" { loop "l"(max = 3) { stage "a" { exec "one" { argv = ["sh", "-c", "echo x >> done.log; echo stop"] } }
			for_each x in ["1"] { exec "one" { argv = ["echo", "go"] } } } until one.stdout == "stop" }`,
			"x"},
		{"a string after a list that has the name too", `pipeline "p" { for_each x in ["1", "2"] { exec "one" { argv = ["echo", x] } } exec "one" { argv = ["echo", "direct"] }
			exec "two" { after [x, one] argv = ["sh", "-c", "echo $0 >> done.log", "${one.stdout}"] } }`,
			"direct"},
		{"a string after a template that has the name too", `template t() { exec "one" { argv = ["echo", "inner"] } } pipeline "p" { exec "one" { argv = ["echo", "direct"] } t "u" {}
			exec "two" { after u argv = ["sh", "-c", "echo $0 >> done.log", "${one.stdout}"] } }`,
			"direct"},
		{"a value that is never there beside a string", `pipeline "p" { stage "s" { exec "one" { argv = ["sh", "-c", "echo hi", "${late.stdout}"] }
			stage "a" { exec "two" { after one argv = ["sh", "-c", "echo $0 >> done.log", one.stdout] } } stage "b" { exec "late" { argv = ["true"] } }
			exec "z" { argv = ["echo", y.stdout] } } stage "c" { exec "y" { argv = ["true"] } } }`,
			"hi"},
		{"what a loop yields", `pipeline "p" { loop "l"(max = 2, seed = "s") { exec "two" { argv = ["sh", "-c", "echo $0 >> done.log", state] }
			stage "a" { exec "one" { argv = ["echo", "a"] } } for_each x in ["1"] { exec "one" { argv = ["echo", "item"] } } yield = one.stdout } until false }`,
			"a s"},
		{"a step of the same name further out", `pipeline "p" { exec "one" { argv = ["echo", "outer"] }
			stage "s" { exec "one" { argv = ["sh", "-c", "echo $0 >> done.log", "${one.stdout}"] } } }`,
			"outer"},
		{"its own name in a list", `pipeline "p" { for_each x in ["a", "b"] { exec "one" { argv = ["sh", "-c", "echo $0:$1 | tee -a done.log", x, "${one.stdout}"] } } }`,
			"a:${one.stdout} b:${one.stdout}"},
		{"its own name in a template used twice", `template t(x: string) { stage "s" { exec "one" { argv = ["sh", "-c", "echo $0:$1 | tee -a done.log", x, "${one.stdout}"] } } }
			pipeline "p" { t "u" { x = "a" } t "v" { x = "b" } }`,
			"a:${one.stdout} b:${one.stdout}"},
		{"its own name in a list with a step further out", `pipeline "p" { exec "one" { argv = ["echo", "outer"] } for_each x in ["a", "b"] { stage "s" { exec "one" { argv = ["sh", "-c", "echo $0:$1 | tee -a done.log", x, "${one.stdout}"] } } } }`,
			"a:outer b:outer"},
		{"its own name and a step after the loop", `pipeline "p" { loop "l"(max = 2) { exec "one" { argv = ["sh", "-c", "echo x=$0 >> done.log; echo x", "${one.stdout}"] } } until false exec "one" { after l argv = ["echo", "late"] } }`,
			"x=${one.stdout} x=x"},
		{"its own name and a stage after the loop", `pipeline "p" { loop "l"(max = 2) { exec "one" { argv = ["sh", "-c", "echo x=$0 >> done.log; echo x", "${one.stdout}"] } } until false stage "s" { exec "one" { argv = ["echo", "late"] } } }`,
			"x=${one.stdout} x=x"},
		{"its own name and a skipped step", `pipeline "p" { exec "one" { when = false argv = ["echo", "seed"] } loop "l"(max = 2) { exec "one" { argv = ["sh", "-c", "echo x=$0 >> done.log; echo x", "${one.stdout}"] } } until false }`,
			"x=${one.stdout} x=x"},
		{"its own name in two stages of a loop", `pipeline "p" { loop "l"(max = 2) { stage "a" { exec "one" { argv = ["sh", "-c", "echo a=$0 >> done.log; echo a", "${one.stdout}"] } } stage "b" { exec "one" { argv = ["sh", "-c", "echo b=$0 >> done.log; echo b", "${one.stdout}"] } } } until false }`,
			"a=${one.stdout} a=a b=a b=a"},
		{"its own name in stages that follow each other", `pipeline "p" { stage "a" { exec "one" { argv = ["sh", "-c", "echo a=$0 >> done.log; echo a", "${one.stdout}"] } } stage "b" { exec "one" { argv = ["sh", "-c", "echo b=$0 >> done.log; echo b", "${one.stdout}"] } } }`,
			"a=${one.stdout} b=a"},
		{"its own name in stages below another step", `pipeline "p" { exec "one" { argv = ["echo", "base"] } stage "s" { stage "a" { exec "one" { argv = ["sh", "-c", "echo a=$0 >> done.log; echo a", "${one.stdout}"] } } stage "b" { exec "one" { argv = ["sh", "-c", "echo b=$0 >> done.log; echo b", "${one.stdout}"] } } } }`,
			"a=base b=base"},
		{"its own name side by side", `pipeline "p" { parallel "q" { stage "a" { exec "one" { argv = ["sh", "-c", "echo a=$0 >> done.log; echo a", "${one.stdout}"] } } stage "b" { exec "one" { argv = ["sh", "-c", "echo b=$0 >> done.log; echo b", "${one.stdout}"] } } } }`,
			"a=${one.stdout} b=${one.stdout}"},
		{"its own name side by side in an order", `pipeline "p" { parallel "q" { stage "a" { after b exec "one" { argv = ["sh", "-c", "echo a=$0 >> done.log; echo a", "${one.stdout}"] } } stage "b" { exec "one" { argv = ["sh", "-c", "echo b=$0 >> done.log; echo b", "${one.stdout}"] } } stage "c" { after a exec "one" { argv = ["sh", "-c", "echo c=$0 >> done.log; echo c", "${one.stdout}"] } } } }`,
			"a=b b=${one.stdout} c=a"},
		{"its own name in a list before a stage", `pipeline "p" { for_each x in ["1"] { exec "one" { argv = ["sh", "-c", "echo x=$0 >> done.log; echo x", "${one.stdout}"] } } stage "z" { exec "one" { argv = ["echo", "late"] } } }`,
			"x=${one.stdout}"},
		{"its own name beside a slow step", `pipeline "p" { parallel "q" { exec "one" { argv = ["sh", "-c", "sleep 0.3; echo base"] } exec "prep" { argv = ["true"] } stage "s" { after prep exec "one" { argv = ["sh", "-c", "echo s=$0 >> done.log; echo s", "${one.stdout}"] } } } }`,
			"s=base"},
		{"its own name in a list beside a slow step", `pipeline "p" { exec "one" { argv = ["sh", "-c", "sleep 0.3; echo base"] } exec "prep" { argv = ["true"] } for_each x in ["a", "b"] { exec "one" { after prep argv = ["sh", "-c", "echo l=$0 >> done.log; echo l", "${one.stdout}"] } } }`,
			"l=base l=base"},
		{"its own name in a race", `pipeline "p" { race "r" { exec "one" { argv = ["sh", "-c", "sleep 5"] } stage "s" { exec "one" { argv = ["sh", "-c", "echo s=$0 >> done.log; echo s", "${one.stdout}"] } } } }`,
			"s=${one.stdout}"},
		{"its own output of the round before", `pipeline "p" { loop "l"(max = 2) { exec "one" { argv = ["sh", "-c", "echo $0: | tee -a done.log", "${one.stdout}"] } } until false }`,
			"${one.stdout}: ${one.stdout}::"},
		{"a step further out than the loop", `pipeline "p" { exec "one" { argv = ["echo", "outer"] }
			loop "l"(max = 2) { exec "one" { argv = ["sh", "-c", "echo $0: | tee -a done.log", "${one.stdout}"] } } until false }`,
			"outer: outer:"},
		{"a field that a record lacks", `pipeline "p" { for_each x in [{ a = "1" }] { exec "two" { argv = ["sh", "-c", "echo $0:$1 >> done.log", x.a, x.missing] } } }`,
			"1:"},
		{"an argument passed on by the same name", `template inner(x: string) { exec "two" { argv = ["sh", "-c", "echo $0:$1 >> done.log", x, "${x}"] } }
			template outer(x: string) { inner "i" { x = x } } pipeline "p" { outer "o" { x = "v" } }`,
			"v:v"},
		{"an argument with its own name in a string", `template inner(x: string) { exec "two" { argv = ["sh", "-c", "echo $0:$1 >> done.log", x, "${x}"] } }
			template outer(x: string) { inner "i" { x = "${x}/${x}" } } pipeline "p" { outer "o" { x = "v" } }`,
			"v/v:v/v"},
		{"arguments that change places", `template inner(x: string, y: string) { exec "two" { argv = ["sh", "-c", "echo $0:$1:$2 >> done.log", x, y, "${x}${y}"] } }
			template outer(x: string, y: string) { inner "i" { x = y y = x } } pipeline "p" { outer "o" { x = "1" y = "2" } }`,
			"2:1:21"},
		{"a list over its own name", `template t(x: string) { for_each x in ["${x}/${x}"] { exec "two" { argv = ["sh", "-c", "echo $0 >> done.log", x] } } }
			pipeline "p" { t "o" { x = "v" } }`,
			"v/v"},
		{"an argument of a function", `fn twice(x: string) -> string = "${x}${x}" pipeline "p" { let x = "a" exec "two" { argv = ["sh", "-c", "echo $0 >> done.log", twice("<${x}>")] } }`,
			"<a><a>"},
		{"a parameter behind an argument", `param region: string = "eu" param y: string = "outer"
			template t(x: string, y: string) { exec "two" { argv = ["sh", "-c", "echo $0:$1 >> done.log", x, "r-${x}"] } }
			pipeline "p" { t "a" { x = region y = "1" } t "b" { x = y y = "inner" } }`,
			"eu:r-eu outer:r-outer"},
		{"an item of a list behind an argument", `template t(x: string) { exec "two" { argv = ["sh", "-c", "echo $0:$1 >> done.log", x, "r-${x}"] } }
			pipeline "p" { for_each row in ["1", "2"] { concurrency = 2 t "a" { x = row } } }`,
			"1:r-1 2:r-2"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newCrashRig(t, tc.src)
			rec, err := r.run()
			wantStatus(t, rec, err, "ok")
			got := r.done()
			slices.Sort(got)
			if strings.Join(got, " ") != tc.want {
				t.Fatalf("got %q, want %q", strings.Join(got, " "), tc.want)
			}
		})
	}
}

// A list that is read from the output of a step waits for that step.
func TestAListWaitsForItsSource(t *testing.T) {
	const list = `for_each r in manifest(one.stdout) { exec "two" { argv = ["sh", "-c", "echo $0 >> done.log", r.name] } }`
	for name, src := range map[string]string{
		"beside the step":        `parallel "q" { exec "one" { argv = ["sh", "-c", "sleep 0.3; printf rows.jsonl"] } ` + list + ` }`,
		"in another stage":       `parallel "q" { stage "a" { exec "one" { argv = ["sh", "-c", "sleep 0.3; printf rows.jsonl"] } } stage "b" { ` + list + ` } }`,
		"with a name used twice": `stage "a" { stage "x" { exec "one" { argv = ["printf", "rows.jsonl"] } } } stage "b" { exec "one" { argv = ["echo", "other"] } } stage "c" { ` + list + ` }`,
	} {
		t.Run(name, func(t *testing.T) {
			r := newCrashRig(t, `pipeline "p" { `+src+` }`)
			r.write("rows.jsonl", "{\"name\":\"n1\"}\n")
			rec, err := r.run()
			wantStatus(t, rec, err, "ok")
			wantDone(t, r.done(), "n1")
		})
	}
}

// Only a value that a step takes as it is feeds the step's input. In a string it
// is part of that string.
func TestAValueInAStringIsNotInput(t *testing.T) {
	r := newCrashRig(t, `pipeline "p" { exec "one" { argv = ["echo", "data"] }
		exec "two" { argv = ["sh", "-c", "echo $0:$(cat) >> done.log", "${one.stdout}"] }
		exec "three" { argv = ["sh", "-c", "echo $0:$(cat) >> done.log", one.stdout] } }`)
	rec, err := r.run()
	wantStatus(t, rec, err, "ok")
	got := r.done()
	slices.Sort(got)
	if want := "data: data:data"; strings.Join(got, " ") != want {
		t.Fatalf("got %q, want %q", strings.Join(got, " "), want)
	}
}

// A part of a plan holds no step that the selected one does not need.
func TestAPartOfThePlanHoldsNoMore(t *testing.T) {
	step := func(name, more string) string {
		return `exec "` + name + `" { ` + more + ` argv = ["sh", "-c", "echo $0` + name + ` >> done.log", r.name] } `
	}
	for name, tc := range map[string]struct{ src, want string }{
		"beside a step that waits": {`parallel "q" { exec "other" { argv = ["true"] } stage "s" { exec "two" { argv = ["sh", "-c", "echo two >> done.log"] } ` +
			`exec "three" { after other argv = ["sh", "-c", "echo three >> done.log"] } } }`, "two"},
		"one step of a list": {`for_each r in manifest("rows.jsonl") { ` + step("one", "") + step("two", "") + `}`, "n1two"},
	} {
		t.Run(name, func(t *testing.T) {
			r := newPartRig(t, `pipeline "p" { `+tc.src+` }`, eusocia.SelectOptions{Targets: []string{"two"}})
			r.write("rows.jsonl", "{\"name\":\"n1\"}\n")
			rec, err := r.run()
			wantStatus(t, rec, err, "ok")
			wantDone(t, r.done(), tc.want)
		})
	}
}

// newPartRig is a crashRig that runs a part of the workflow in src.
func newPartRig(t *testing.T, src string, part eusocia.SelectOptions) *crashRig {
	t.Helper()
	r := newCrashRig(t, src)
	ir, _, err := compile.Source("test.eus", []byte(src), compile.Options{Dialects: []eusocia.Dialect{core.Dialect()}, TargetName: local.TargetID})
	if err != nil {
		t.Fatal(err)
	}
	if ir, err = eusocia.SelectSubgraph(ir, part); err != nil {
		t.Fatal(err)
	}
	r.plan, _ = local.NewTarget().Lower(ir, eusocia.LowerOptions{})
	return r
}

// A part of a plan does what it does in the whole plan.
func TestNamesInAPartOfThePlan(t *testing.T) {
	const url = `stage "a" { stage "deep" { exec "one" { argv = ["echo", "deep"] } } } stage "b" { exec "one" { argv = ["echo", "shallow"] } }`
	const two = `exec "two" { argv = ["sh", "-c", "echo $0:$1 >> done.log", one.stdout, "${one.stdout}"] }`
	for _, tc := range []struct {
		name, src, want string
		part            eusocia.SelectOptions
	}{
		{"equal names in stages", `stage "s" { ` + url + ` stage "c" { ` + two + ` } }`, "deep:deep",
			eusocia.SelectOptions{Targets: []string{"two"}}},
		{"a list before a block", `stage "s" { for_each x in ["1", "2"] { stage "t" { exec "one" { argv = ["echo", x] } } } stage "b" { exec "one" { argv = ["echo", "block"] } } stage "c" { ` + two + ` } }`, "2:2",
			eusocia.SelectOptions{Targets: []string{"two"}}},
		{"parts of a parallel", `parallel "q" { stage "a" { exec "one" { argv = ["sh", "-c", "sleep 0.3; echo late"] } } stage "b" { ` + two + ` } }`, "late:late",
			eusocia.SelectOptions{Targets: []string{"two"}}},
		{"without a step that is always skipped", `stage "s" { stage "a" { exec "one" { when = false argv = ["true"] } } stage "b" { exec "one" { argv = ["echo", "b"] } } ` + two + ` }`, "b:b",
			eusocia.SelectOptions{From: []string{"root.p.s.b.one"}}},
		{"the end of a loop", `loop "l"(max = 3) { stage "a" { exec "one" { when = false argv = ["true"] } } stage "b" { exec "one" { argv = ["sh", "-c", "echo b | tee -a done.log"] } } } until one.stdout == "b"`, "b",
			eusocia.SelectOptions{Targets: []string{"root.p.l.b.one"}}},
		{"without the last item of a list", `for_each x in ["1", "2", "3"] { exec "one" { argv = ["echo", x] } }
			exec "two" { after x argv = ["sh", "-c", "echo $0:$1 >> done.log", one.stdout, "${one.stdout}"] }`, ":${one.stdout}",
			eusocia.SelectOptions{From: []string{"root.p.x[0].one", "root.p.x[1].one"}}},
		{"without what comes before", `stage "a" { exec "one" { argv = ["echo", "gone"] } } stage "b" { ` + two + ` exec "x" { after two argv = ["true"] } } stage "c" { exec "one" { after two argv = ["echo", "other"] } }`, ":${one.stdout}",
			eusocia.SelectOptions{From: []string{"two"}}},
		{"without the step that it means", `exec "z" { argv = ["true"] } stage "s" { ` + url + ` } for_each y in ["1"] { exec "one" { after z argv = ["echo", "other"] } }
			exec "two" { after y argv = ["sh", "-c", "echo $0:$1 >> done.log", one.stdout, "${one.stdout}"] }`, ":${one.stdout}",
			eusocia.SelectOptions{From: []string{"z"}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newPartRig(t, `pipeline "p" { `+tc.src+` }`, tc.part)
			rec, err := r.run()
			wantStatus(t, rec, err, "ok")
			wantDone(t, r.done(), tc.want)
		})
	}
}

// The end of a loop and the value of a region look inside it.
func TestNamesInsideARegion(t *testing.T) {
	r := newCrashRig(t, `pipeline "p" { loop "l"(max = 5) { for_each x in ["a", "b"] {
		exec "one" { argv = ["sh", "-c", "echo $0 >> done.log; test $0 = a || echo stop", x] } } } until one.stdout == "stop" }`)
	rec, err := r.run()
	wantStatus(t, rec, err, "ok")
	if got := r.done(); len(got) != 2 {
		t.Fatalf("ran %v, want one round", got)
	}
}

// A gate asks the steps that it names, whatever else has failed.
func TestGateAsksTheStepsItNames(t *testing.T) {
	const noise = ` parallel "noise" { exec "x" { argv = ["false"] } exec "one" { argv = ["false"] } }`
	for _, tc := range []struct{ name, src, want string }{
		{"a value of a step", `parallel "q" { exec "one" { argv = ["sleep", "0.3"] } gate "g" { after one require = [one.ok] } exec "two" { after g argv = ["sh", "-c", "echo two >> done.log"] }` + noise + ` }`, "two"},
		{"a step", `exec "one" { argv = ["true"] } gate "g" { after one require = [one] } exec "two" { after g argv = ["sh", "-c", "echo two >> done.log"] }`, "two"},
		{"without after", `exec "one" { argv = ["sleep", "0.2"] } gate "g" { require = [one] } exec "two" { after g argv = ["sh", "-c", "echo two >> done.log"] }`, "two"},
		{"a step that failed", `exec "one" { argv = ["false"] } gate "g" { require = [one.ok] } exec "two" { after g argv = ["sh", "-c", "echo two >> done.log"] }`, ""},
		{"its own name", `exec "g" { argv = ["sh", "-c", "sleep 0.3; echo true"] } exec "prep" { argv = ["true"] }
			for_each x in ["1"] { gate "g" { after prep require = ["g.stdout"] } exec "two" { after g argv = ["sh", "-c", "echo two >> done.log"] } }`, "two"},
		{"after a list that has the name too", `for_each x in ["1", "2"] { exec "one" { argv = ["echo", "true"] } } exec "one" { argv = ["echo", "false"] }
			gate "g" { after x require = ["one.stdout"] } exec "two" { after g argv = ["sh", "-c", "echo two >> done.log"] }`, ""},
		{"either of two stages", `stage "a" { when = false exec "one" { argv = ["true"] } } stage "b" { exec "one" { argv = ["true"] } } gate "g" { require = [one] } exec "two" { after g argv = ["sh", "-c", "echo two >> done.log"] }`, "two"},
		{"its own item", `for_each x in ["0", "1"] { exec "one" { argv = ["sh", "-c", "exit $0", x] } gate "g" { after one require = [one.ok] }
			exec "two" { after g argv = ["sh", "-c", "echo $0 >> done.log", x] } }`, "0"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newCrashRig(t, `pipeline "p" { `+tc.src+` }`)
			_, _ = r.run()
			if got := strings.Join(r.done(), " "); got != tc.want {
				t.Fatalf("ran %q, want %q", got, tc.want)
			}
		})
	}
}

// What an item skips, it has no result of, not even one from an earlier round.
func TestItemsDoNotSeeEarlierRounds(t *testing.T) {
	r := newCrashRig(t, `pipeline "p" { loop "l"(max = 2) {
		exec "n" { argv = ["sh", "-c", "echo x >> n; echo $(wc -l < n)"] }
		for_each x in ["a", "b"] { concurrency = 2
			exec "one" { after n when = n.stdout == "1" argv = ["echo", x] }
			exec "two" { after one argv = ["sh", "-c", "echo $0:$1:$2 >> done.log", n.stdout, x, one.stdout] } }
		exec "last" { after two argv = ["sh", "-c", "echo last:$0 >> done.log", one.stdout] } } until false }`)
	rec, err := r.run()
	wantStatus(t, rec, err, "ok")
	got := r.done()
	slices.Sort(got)
	if want := "1:a:a 1:b:b 2:a: 2:b: last: last:b"; strings.Join(got, " ") != want {
		t.Fatalf("got %q, want %q", strings.Join(got, " "), want)
	}
}

func TestJoinTakesItsInputsInOrder(t *testing.T) {
	for range 8 {
		r := newCrashRig(t, `pipeline "p" { exec "a" { argv = ["echo", "a"] } exec "b" { argv = ["echo", "b"] } exec "c" { argv = ["echo", "c"] } exec "d" { argv = ["echo", "d"] }
			join "j" { after [a, b, c, d] } exec "two" { after j argv = ["sh", "-c", "echo $0 >> done.log", j.result] } }`)
		rec, err := r.run()
		wantStatus(t, rec, err, "ok")
		if got := strings.Join(r.done(), " "); got != "a" {
			t.Fatalf("the result of join is %q, want that of its first input", got)
		}
	}
}
