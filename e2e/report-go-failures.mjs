import { appendFileSync, readFileSync } from 'node:fs';

// Keep diagnostics visible in both the job log and the step summary.
const [, , jsonlPath] = process.argv;
const outputs = new Map();
const running = new Map();
const failures = [];
for (const line of readFileSync(jsonlPath, 'utf8').split('\n')) {
  if (!line.startsWith('{')) continue;
  const event = JSON.parse(line);
  const key = event.ImportPath ?? `${event.Package} ${event.Test ?? '(package)'}`;
  switch (event.Action) {
    case 'build-output':
    case 'output':
      outputs.set(key, (outputs.get(key) ?? '') + event.Output);
      break;
    case 'run':
      running.set(key, event.Package);
      break;
    case 'pass':
    case 'skip':
      running.delete(key);
      outputs.delete(key);
      break;
    case 'fail':
      running.delete(key);
      // A timeout can end the package without a fail event for the test
      // that owns the panic. Other packages may still be running.
      if (!event.Test) {
        for (const [test, pkg] of running) {
          if (pkg !== event.Package) continue;
          failures.push(test);
          running.delete(test);
        }
      }
      // A parent can have its own cleanup error in addition to a failed child.
      failures.push(key);
      if (event.FailedBuild) {
        const compiler = outputs.get(event.FailedBuild) ?? '';
        outputs.set(key, compiler + (outputs.get(key) ?? ''));
      }
      break;
  }
}

// Keep the panic message as well as the tail of long stack traces.
function diagnostics(key) {
  const lines = (outputs.get(key) ?? '').trimEnd().split('\n');
  const panic = lines.findIndex(line => line.startsWith('panic:'));
  if (panic >= 0 && panic < lines.length - 60) {
    return [...lines.slice(panic, panic + 30), '…', ...lines.slice(-30)].join('\n');
  }
  return lines.slice(-60).join('\n');
}

console.log(`${failures.length} failing Go test result(s):`);
for (const key of failures) {
  console.log(`::group::FAIL ${key}`);
  console.log(diagnostics(key));
  console.log('::endgroup::');
}

if (process.env.GITHUB_STEP_SUMMARY) {
  const sections = failures.map(key => {
    const output = diagnostics(key).replace(/^/gm, '    ');
    return `<details><summary>FAIL ${key}</summary>\n\n${output}\n\n</details>\n`;
  });
  appendFileSync(process.env.GITHUB_STEP_SUMMARY, `### Failing Go tests\n\n${sections.join('\n')}\n`);
}
