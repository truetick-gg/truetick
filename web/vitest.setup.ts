import "@testing-library/jest-dom";
import { configure } from "@testing-library/react";

// waitFor/findBy give up after 1 s by default. On the CI runner with two
// vitest workers a first render can take longer than that: run 36214865924 lost
// three tests at 1014-1282 ms that pass locally. 4 s stays under the 5 s test
// timeout; only a genuinely failing wait gets slower.
configure({ asyncUtilTimeout: 4000 });
