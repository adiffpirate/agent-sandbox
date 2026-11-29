/* ui.js — the panel's tiny DOM helpers.

   XSS house rule (Task 10 pins it in the browser): dynamic values never
   reach innerHTML. Everything here builds real DOM nodes; strings from the
   server (error messages, names) enter the document only via textContent
   or attribute setters. Views import el/svgIcon/clear from here instead of
   each carrying their own copy.
*/

export function el(tag, className, text) {
  const node = document.createElement(tag);
  if (className) node.className = className;
  if (text !== undefined) node.textContent = text;
  return node;
}

export function svgIcon(name) {
  const svg = document.createElementNS("http://www.w3.org/2000/svg", "svg");
  svg.setAttribute("class", "icon");
  const use = document.createElementNS("http://www.w3.org/2000/svg", "use");
  use.setAttribute("href", "#icon-" + name);
  svg.appendChild(use);
  return svg;
}

export function clear(node) {
  while (node.firstChild) node.removeChild(node.firstChild);
}
