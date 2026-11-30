/* global module */
// Writes every px font size as rem, so text set with a px utility
// (text-[13px]) still follows the reader's browser font size (WCAG 1.4.4).
module.exports = () => ({
  postcssPlugin: "kuso-rem-font-size",
  Declaration: {
    "font-size": (d) => {
      const m = /^([\d.]+)px$/.exec(d.value);
      if (m) d.value = `${Number(m[1]) / 16}rem`;
    },
  },
});
module.exports.postcss = true;
