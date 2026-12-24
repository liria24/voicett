import {
    branches,
    dish,
    drawer,
    loupe,
    padlock,
    plug,
    rebuild,
    router,
    sieve,
    terminal,
    vault,
} from "@lucasmarkes/hairline";
import type { Figure } from "@lucasmarkes/hairline";
import type { HairlineFigureKind } from "~~/shared/types/hairline";

type HairlineOptions = Parameters<typeof vault>[1];
type FigureFactory = (el: HTMLElement, options?: HairlineOptions) => Figure;

const FIGURE_FACTORIES: Readonly<Record<HairlineFigureKind, FigureFactory>> = {
    vault,
    padlock,
    loupe,
    dish,
    router,
    drawer,
    branches,
    rebuild,
    terminal,
    plug,
    sieve,
};

export function createHairlineFigure(
    kind: HairlineFigureKind,
    el: HTMLElement,
    options?: HairlineOptions,
): Figure {
    return FIGURE_FACTORIES[kind](el, options);
}
