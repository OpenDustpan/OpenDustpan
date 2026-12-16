## 1. Enforce the probe deadline rule

- [x] 1.1 Reproduce the five late failures on main and check that an early deadline error also fails closed.
- [x] 1.2 Require the dial result to confirm a timeout. Check the race tests in internal/runnerroute and cmd/dustpan-launcher and the hostile cases from job-proxy-sandbox-isolation task 2.7.
