// Package manyrelocs has twelve functions whose embedded form does not
// compile: they are generic over a set that contains a string type, and the
// helper for arithmetic needs numbers. The compiler reports ten errors by
// default, so without -e the embedded build would have to be repeated again
// and again.
package manyrelocs

func Add0[T ~int | ~string](a, b T) T { return a + b }

func Add1[T ~int | ~string](a, b T) T { return a + b }

func Add2[T ~int | ~string](a, b T) T { return a + b }

func Add3[T ~int | ~string](a, b T) T { return a + b }

func Add4[T ~int | ~string](a, b T) T { return a + b }

func Add5[T ~int | ~string](a, b T) T { return a + b }

func Add6[T ~int | ~string](a, b T) T { return a + b }

func Add7[T ~int | ~string](a, b T) T { return a + b }

func Add8[T ~int | ~string](a, b T) T { return a + b }

func Add9[T ~int | ~string](a, b T) T { return a + b }

func Add10[T ~int | ~string](a, b T) T { return a + b }

func Add11[T ~int | ~string](a, b T) T { return a + b }
