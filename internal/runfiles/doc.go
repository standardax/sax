// Package runfiles defines the files sax writes in a run folder beside record.json and
// verdict.json: the judge's judgments.json, selection.json, classification.json, pick.json,
// fix.json, vendor-spend.json, report -runs' lines, and the process trace's processes.jsonl
// (LoadTrace). It is a leaf (record.json's and verdict.json's types, in rec and verdict, the
// trace's, in proctrace, and the standard library only), so the public results
// package can name them without linking what writes them. The packages that write them (llm,
// measure) keep their old names as aliases, and their state in their own wrappers.
package runfiles
