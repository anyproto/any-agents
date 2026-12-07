// Small view pieces shared by the mod's parts.

import { div } from "gpui-kit";
import { h_flex } from "gpui-base";

// The connection error, with a way to reconnect now.
export function errorLine(t, live, id) {
  return h_flex()
    .id(id)
    .gap(8)
    .items_center()
    .min_w(0)
    .child(div().flex_1().min_w(0).truncate().text_color(t.dim).child(live.error))
    .child(
      div()
        .id(`${id}-reconnect`)
        .flex_none()
        .text_color(t.accent)
        .cursor_pointer()
        .hover((s) => s.text_color(t.foreground))
        .on_click((_e, cx) => {
          live.reconnect(cx);
          cx.notify();
        })
        .child("Reconnect"),
    );
}
