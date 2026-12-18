## Design

The wait for the server reads the output of the process that the start made, so a bind refusal is known at once and is not a silent 30 s wait. A restart cannot reserve its port while the server is down, so the start tries again; the bound stays binaryStartTimeout.
