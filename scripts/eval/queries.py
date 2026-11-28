# Queries for scripts/eval/evaluate.py. POS: image group -> [(text, language, has an article)]; SUB: sub-label
# (the middle part of the file name) -> queries; NEG: things that are not in the image set.
POS = {
 "cat":      [("cat","en",0),("a cat","en",1),("kitten","en",0),("Katze","de",0),("eine Katze","de",1)],
 "dog":      [("dog","en",0),("a dog","en",1),("puppy","en",0),("Hund","de",0),("ein Hund","de",1)],
 "car":      [("car","en",0),("a car","en",1),("sports car","en",0),("Auto","de",0),("ein Auto","de",1),("Sportwagen","de",0)],
 "pizza":    [("pizza","en",0),("a pizza","en",1),("Pizza","de",0)],
 "hamburger":[("hamburger","en",0),("a burger","en",1),("Hamburger","de",0)],
 "sushi":    [("sushi","en",0),("Sushi","de",0)],
 "icecream": [("ice cream","en",0),("Eis","de",0),("Eiscreme","de",0)],
 "fries":    [("french fries","en",0),("Pommes frites","de",0)],
 "donut":    [("donut","en",0),("Donut","de",0)],
 "flower":   [("flower","en",0),("a flower","en",1),("Blume","de",0),("eine Blume","de",1)],
 "tool":     [("tool","en",0),("Werkzeug","de",0),("hammer","en",0),("drill","en",0),("Bohrmaschine","de",0),("screwdriver","en",0)],
 "beach":    [("beach","en",0),("Strand","de",0)],
 "mountain": [("mountain","en",0),("Berg","de",0)],
 "bicycle":  [("bicycle","en",0),("Fahrrad","de",0)],
 "sailboat": [("sailboat","en",0),("Segelboot","de",0)],
}
SUB = {"sunflower":[("sunflower","en",0),("Sonnenblume","de",0)], "rose":[("rose","en",0),("Rose","de",0)]}
NEG = ["elephant","Elefant","spaceship","Raumschiff","piano","Klavier","castle","Burg","airplane","Flugzeug","giraffe","Giraffe","guitar","Gitarre","computer","a person reading a book"]
def texts():
    """Every distinct query text, for the embedding step."""
    out = set(NEG)
    for lst in list(POS.values()) + list(SUB.values()):
        out.update(q for q, _, _ in lst)
    return sorted(out)
