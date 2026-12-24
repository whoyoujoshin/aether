import { Markdown } from "./Markdown";
import guide from "../content/minersStartHere.md?raw";

/** The ASIC / pool guide, kept as the reviewed "Miners start here" text. */
export function MinersStartHere() {
  return (
    <section className="card card-pad miners-guide" aria-labelledby="miners-start-here">
      <div className="eyebrow red">Pool mining</div>
      <div id="miners-start-here">
        <Markdown source={guide} />
      </div>
    </section>
  );
}
