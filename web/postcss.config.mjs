import path from "node:path";
import process from "node:process";

// Plugins are named by path: Turbopack resolves them outside this file.
export default {
  plugins: {
    "@tailwindcss/postcss": {},
    [path.join(process.cwd(), "postcss.rem-font-size.cjs")]: {},
  },
};
