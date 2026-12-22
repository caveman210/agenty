package main

func main() {
	os.Exit(run())
}

func run() int {
	//add some sort of conditional here
	if os.GetEnv("DEBUG") != "" {
	}

}
