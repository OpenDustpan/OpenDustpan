### The Go SDK gives each job output one source

The fields `Path` and `Args` of `job.Output` are now methods. Change
field reads to `output.Path()` and `output.Args()`. The latter returns
a copy of the arguments.

Use `job.FileOutput(kind, path)` for a file and `job.ProgramOutput(args)`
for a program that prints the readable plan. Replace the output to change
its source. Only the server can declare `job.StandardOutput()` for a
Pulumi preview.
