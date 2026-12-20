package main

import (
	"bufio"
	"fmt"
	"io"
	"os"
)

func main() {
	in := bufio.NewReader(os.Stdin)
	var total, n float64
	for {
		_, err := fmt.Fscan(in, &n)
		if err == io.EOF {
			break
		}
		if err != nil {
			fmt.Println("Expected numbers separated by spaces")
			os.Exit(1)
		}
		total += n
	}
	fmt.Printf("sum = %g\n", total)
}
