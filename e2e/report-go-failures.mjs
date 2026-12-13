import { appendFileSync, readFileSync } from 'node:fs';

// `go test -json` keeps the job log quiet, so a red run named no test unless
// someone downloaded the artifact. Print each failing test with its own output,
// in the log and in the step summary, so the run itself says what broke.
const [, , jsonlPath] = process.argv;
const outputs = new Map();
const failures = [];
for (const line of readFileSync(jsonlPath, 'utf8').split('\n')) {
  if (!line.startsWith('{')) continue;
  const event = JSON.parse(line);
  const key = `${event.Package} ${event.Test ?? '(package)'}`;
  if (event.Action === 'output') outputs.set(key, (outputs.get(key) ?? '') + event.Output);
  if (event.Action === 'fail') failures.push(key);
}

// A parent test fails when a subtest does; report only the most specific ones.
const leafFailures = failures.filter((key) => !failures.some((other) => other !== key && other.startsWith(`${key}/`)));
const outputTail = (key) => (outputs.get(key) ?? '').split('\n').slice(-60).join('\n');

console.log(`${leafFailures.length} failing Go test result(s):`);
for (const key of leafFailures) {
  console.log(`::group::FAIL ${key}`);
  console.log(outputTail(key));
  console.log('::endgroup::');
}

if (process.env.GITHUB_STEP_SUMMARY) {
  const sections = leafFailures.map((key) => `<details><summary>FAIL ${key}</summary>\n\n\`\`\`\n${outputTail(key)}\n\`\`\`\n</details>\n`);
  appendFileSync(process.env.GITHUB_STEP_SUMMARY, `### Failing Go tests\n\n${sections.join('\n')}\n`);
}
