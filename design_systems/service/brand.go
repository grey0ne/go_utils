package service

import (
	"errors"
	"fmt"
	"math"
	"strconv"
)

// Brand is a project's accent: the values of --brand and --brand-dark in its stylesheet, and of
// --brand-text / --brand-dark-text when it sets them ("" for the defaults).
type Brand struct {
	Light, Dark         string // #rrggbb
	LightText, DarkText string // #rrggbb, default #ffffff and #0d1220
}

// The surfaces the accent sits on (tokens.css), light and dark.
var (
	lightSurfaces = []string{"#f6f7f9", "#ffffff"}
	darkSurfaces  = []string{"#14171d", "#1c2028"}
)

// CheckBrand is the test of a project's brand: as links and outlines it reads on the backgrounds,
// and its text reads on it as a primary button, at WCAG AA (4.5:1) in both themes.
//
//	func TestBrand(t *testing.T) {
//		if err := service.CheckBrand(service.Brand{Light: "#7c4dde", Dark: "#a37fff"}); err != nil { t.Fatal(err) }
//	}
func CheckBrand(b Brand) error {
	if b.LightText == "" {
		b.LightText = "#ffffff"
	}
	if b.DarkText == "" {
		b.DarkText = "#0d1220"
	}
	var errs []error
	check := func(theme, what, fg, bg string) {
		r, err := Contrast(fg, bg)
		if err != nil {
			errs = append(errs, fmt.Errorf("%s %s: %w", theme, what, err))
		} else if r < 4.5 {
			errs = append(errs, fmt.Errorf("%s: %s %s on %s is %.2f:1, below 4.5:1", theme, what, fg, bg, r))
		}
	}
	for _, s := range lightSurfaces {
		check("light", "the brand", b.Light, s)
	}
	check("light", "the brand's text", b.LightText, b.Light)
	for _, s := range darkSurfaces {
		check("dark", "the brand", b.Dark, s)
	}
	check("dark", "the brand's text", b.DarkText, b.Dark)
	return errors.Join(errs...)
}

// Contrast is the WCAG contrast ratio of two #rrggbb colours.
func Contrast(a, b string) (float64, error) {
	la, err := luminance(a)
	if err != nil {
		return 0, err
	}
	lb, err := luminance(b)
	if err != nil {
		return 0, err
	}
	return (math.Max(la, lb) + 0.05) / (math.Min(la, lb) + 0.05), nil
}

func luminance(hex string) (float64, error) {
	if len(hex) != 7 || hex[0] != '#' {
		return 0, fmt.Errorf("not a #rrggbb colour: %q", hex)
	}
	var c [3]float64
	for i := range c {
		v, err := strconv.ParseUint(hex[1+2*i:3+2*i], 16, 8)
		if err != nil {
			return 0, fmt.Errorf("not a #rrggbb colour: %q", hex)
		}
		x := float64(v) / 255
		if x <= 0.04045 {
			c[i] = x / 12.92
		} else {
			c[i] = math.Pow((x+0.055)/1.055, 2.4)
		}
	}
	return 0.2126*c[0] + 0.7152*c[1] + 0.0722*c[2], nil
}
