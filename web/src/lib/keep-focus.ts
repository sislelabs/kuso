// keepFocus stops a press from blurring the field being edited: what the
// blur re-renders would move the button from under the pointer, and the
// click would land on nothing.
export function keepFocus(e: { preventDefault: () => void }) {
  e.preventDefault();
}
