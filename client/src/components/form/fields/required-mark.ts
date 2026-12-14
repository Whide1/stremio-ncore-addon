/**
 * Puts a red asterisk after a required field's label with CSS, so the label's
 * text stays exactly the label. The empty alt text (`"*" / ""`) keeps the
 * asterisk out of the field's accessible name too.
 */
export const requiredMarkClass =
  "after:-ml-1 after:text-destructive after:content-['*'_/_'']";
